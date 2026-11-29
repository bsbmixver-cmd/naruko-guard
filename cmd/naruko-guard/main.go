package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/bsbmixver-cmd/naruko-guard/internal/api"
	"github.com/bsbmixver-cmd/naruko-guard/internal/canary"
	"github.com/bsbmixver-cmd/naruko-guard/internal/config"
	"github.com/bsbmixver-cmd/naruko-guard/internal/disk"
	"github.com/bsbmixver-cmd/naruko-guard/internal/logger"
	"github.com/bsbmixver-cmd/naruko-guard/internal/notify"
	"github.com/bsbmixver-cmd/naruko-guard/internal/schedule"
	"github.com/bsbmixver-cmd/naruko-guard/internal/wazuh"
)

var version = "dev"

func main() {
	if len(os.Args) < 2 {
		runDaemon()
		return
	}

	switch os.Args[1] {
	case "version":
		fmt.Printf("Naruko Guard %s\n", version)
	case "mount", "unmount", "status", "disks", "reset-alert":
		runCLI(os.Args[1], os.Args[2:])
	case "-config", "--config":
		// Daemon mode with config flag
		runDaemon()
	default:
		// Check if it's a flag
		if os.Args[1][0] == '-' {
			runDaemon()
		} else {
			fmt.Fprintf(os.Stderr, "Unknown command: %s\n", os.Args[1])
			fmt.Fprintf(os.Stderr, "Usage: naruko-guard [command]\n")
			fmt.Fprintf(os.Stderr, "Commands: mount, unmount, status, disks, reset-alert, version\n")
			os.Exit(1)
		}
	}
}

func runDaemon() {
	configPath := flag.String("config", "/etc/naruko-guard/config.toml", "path to config file")
	showVersion := flag.Bool("version", false, "show version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("Naruko Guard %s\n", version)
		return
	}

	// Load config
	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	// Setup logger
	log := logger.New(cfg.General.LogFile, cfg.General.LogLevel)
	log.Info("naruko-guard starting", "version", version, "config", *configPath)

	// Setup notifiers
	var notifiers []notify.Notifier
	if cfg.Email.Enabled {
		notifiers = append(notifiers, notify.NewEmail(notify.EmailConfig{
			Host:         cfg.Email.SMTPHost,
			Port:         cfg.Email.SMTPPort,
			Username:     cfg.Email.Username,
			Password:     cfg.Email.Password,
			From:         cfg.Email.From,
			To:           cfg.Email.To,
			RateLimitSec: cfg.Email.RateLimitSec,
		}, log))
		log.Info("email notifier enabled")
	}
	if cfg.Discord.Enabled && cfg.Discord.WebhookURL != "" {
		notifiers = append(notifiers, notify.NewDiscord(cfg.Discord.WebhookURL, cfg.Discord.RateLimitSec, log))
		log.Info("discord notifier enabled")
	}
	notifier := notify.NewMulti(log, notifiers...)

	// Setup Wazuh alert writer
	wazuhWriter := wazuh.NewWriter(log, cfg.Wazuh.Enabled)

	// Setup disk controller
	diskCtrl := disk.NewController(log, cfg.IOGuard.TimeoutSec, cfg.IOGuard.PollIntervalSec)
	for _, d := range cfg.Disk {
		diskCtrl.RegisterDisk(d.DiskID(), d.Name, d.VolumeUUID)
	}
	diskCtrl.RefreshStates()

	// Setup Canary monitor (after diskCtrl so alert callback can trigger emergency unmount)
	var monitor *canary.Monitor
	if cfg.Canary.Enabled {
		monitor = canary.NewMonitor(
			cfg.Canary.StateDir,
			cfg.Canary.StaleThresholdSec,
			log,
			func(status canary.Status, message string) {
				handleCanaryAlert(status, message, notifier, diskCtrl, wazuhWriter, log)
			},
		)
	} else {
		monitor = canary.NewDisabledMonitor()
		log.Info("canary monitoring disabled")
	}

	// Start canary monitor
	if err := monitor.Start(); err != nil {
		log.Error("failed to start canary monitor", "error", err)
		os.Exit(1)
	}

	// Mount/unmount functions with canary check
	mountFn := func(serial string) error {
		return doMount(serial, monitor, diskCtrl, notifier, log)
	}
	unmountFn := func(ctx context.Context, serial string) error {
		return doUnmount(ctx, serial, diskCtrl, notifier, log)
	}
	statusFn := func() api.StatusResponse {
		return getStatus(monitor, diskCtrl)
	}
	diskStatusFn := func(serial string) *api.DiskStatus {
		return getDiskStatus(serial, diskCtrl)
	}

	// Setup scheduler
	var schedEntries []schedule.Entry
	for _, s := range cfg.Schedule {
		schedEntries = append(schedEntries, schedule.Entry{
			DiskSerial: s.Disk,
			MountAt:    s.MountAt,
			UnmountAt:  s.UnmountAt,
			Weekdays:   s.Weekdays,
		})
	}
	sched := schedule.New(schedEntries, func(action schedule.Action, diskSerial string) error {
		if action == schedule.ActionMount {
			err := mountFn(diskSerial)
			if err != nil {
				notifier.Notify(notify.Event{
					Type:      notify.EventMountFailed,
					Disk:      diskSerial,
					Message:   fmt.Sprintf("Scheduled mount failed: %v", err),
					Timestamp: time.Now(),
				})
			} else {
				notifier.Notify(notify.Event{
					Type:      notify.EventScheduleMount,
					Disk:      diskSerial,
					Message:   "Scheduled mount completed",
					Timestamp: time.Now(),
				})
			}
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(cfg.IOGuard.TimeoutSec+30)*time.Second)
		defer cancel()
		err := unmountFn(ctx, diskSerial)
		if err != nil {
			notifier.Notify(notify.Event{
				Type:      notify.EventUnmountFailed,
				Disk:      diskSerial,
				Message:   fmt.Sprintf("Scheduled unmount failed: %v", err),
				Timestamp: time.Now(),
			})
		} else {
			notifier.Notify(notify.Event{
				Type:      notify.EventScheduleUnmount,
				Disk:      diskSerial,
				Message:   "Scheduled unmount completed",
				Timestamp: time.Now(),
			})
		}
		return err
	}, log)
	sched.Start()

	// FIX穴3: Wire reset-alert to canary monitor
	resetAlertFn := func() bool {
		return monitor.ResetAlert()
	}

	// Setup API server
	unmountTimeout := time.Duration(cfg.IOGuard.TimeoutSec+30) * time.Second
	apiServer := api.NewServer(cfg.API.Listen, cfg.API.Token, log, mountFn, unmountFn, statusFn, diskStatusFn, resetAlertFn, unmountTimeout)
	if err := apiServer.Start(); err != nil {
		log.Error("failed to start API server", "error", err)
		os.Exit(1)
	}

	log.Info("naruko-guard ready")

	// Wait for signal
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	sig := <-sigCh
	log.Info("received signal, shutting down", "signal", sig)

	// Graceful shutdown
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	sched.Stop()
	monitor.Stop()
	apiServer.Stop(ctx)

	log.Info("naruko-guard stopped")
}

func doMount(serial string, monitor *canary.Monitor, diskCtrl *disk.Controller, notifier notify.Notifier, log *slog.Logger) error {
	// FR-4: Check canary status before mount
	status := monitor.Status()
	switch status {
	case canary.StatusAlert:
		msg := fmt.Sprintf("Mount denied for %s: Canary anomaly detected", serial)
		log.Warn(msg)
		notifier.Notify(notify.Event{
			Type:      notify.EventMountDenied,
			Disk:      serial,
			Message:   msg,
			Timestamp: time.Now(),
		})
		return fmt.Errorf("mount denied: canary alert active")
	case canary.StatusDown:
		log.Warn("canary is down, proceeding with mount", "disk", serial)
	case canary.StatusStale:
		log.Warn("canary not responding, proceeding with mount", "disk", serial)
	}

	if err := diskCtrl.Mount(serial); err != nil {
		return err
	}

	log.Info("mount successful", "disk", serial)
	return nil
}

func doUnmount(ctx context.Context, serial string, diskCtrl *disk.Controller, notifier notify.Notifier, log *slog.Logger) error {
	if err := diskCtrl.Unmount(ctx, serial); err != nil {
		if err.Error() != "" && ctx.Err() == nil {
			notifier.Notify(notify.Event{
				Type:      notify.EventIOTimeout,
				Disk:      serial,
				Message:   fmt.Sprintf("Unmount aborted: %v", err),
				Timestamp: time.Now(),
			})
		}
		return err
	}

	log.Info("unmount successful", "disk", serial)
	return nil
}

func handleCanaryAlert(status canary.Status, message string, notifier notify.Notifier, diskCtrl *disk.Controller, wazuhWriter *wazuh.Writer, log *slog.Logger) {
	switch status {
	case canary.StatusAlert:
		log.Error("CANARY ALERT", "message", message)
		notifier.Notify(notify.Event{
			Type:      notify.EventEmergencyUnmount,
			Message:   message,
			Timestamp: time.Now(),
		})
		// FR-5: Emergency unmount all mounted disks
		guardAction := "alert_only"
		if diskCtrl != nil && diskCtrl.IsAnyMounted() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			errs := diskCtrl.EmergencyUnmountAll(ctx)
			for _, err := range errs {
				log.Error("emergency unmount error", "error", err)
			}
			if len(errs) == 0 {
				guardAction = "disk_disconnected"
				notifier.Notify(notify.Event{
					Type:      notify.EventEmergencyUnmount,
					Message:   "All disks safely unmounted after canary alert",
					Timestamp: time.Now(),
				})
			} else {
				guardAction = "disk_disconnect_partial"
			}
		}
		// Phase 4.5: Wazuh alert output
		wazuhWriter.WriteAlert("anomaly", message, guardAction, "", "")
	case canary.StatusDown:
		log.Warn("canary down", "message", message)
		notifier.Notify(notify.Event{
			Type:      notify.EventCanaryDown,
			Message:   message,
			Timestamp: time.Now(),
		})
	case canary.StatusStale:
		log.Warn("canary stale", "message", message)
		notifier.Notify(notify.Event{
			Type:      notify.EventCanaryStale,
			Message:   message,
			Timestamp: time.Now(),
		})
	}
}

func getStatus(monitor *canary.Monitor, diskCtrl *disk.Controller) api.StatusResponse {
	states := diskCtrl.GetAllStates()
	disks := make([]api.DiskStatus, len(states))
	for i, s := range states {
		disks[i] = api.DiskStatus{
			Serial:      s.Serial,
			Name:        s.Name,
			Mounted:     s.IsMounted,
			LastMount:   s.LastMount,
			LastUnmount: s.LastUnmount,
		}
	}
	return api.StatusResponse{
		Canary: monitor.Status().String(),
		Disks:  disks,
	}
}

func getDiskStatus(serial string, diskCtrl *disk.Controller) *api.DiskStatus {
	s := diskCtrl.GetState(serial)
	if s == nil {
		return nil
	}
	return &api.DiskStatus{
		Serial:      s.Serial,
		Name:        s.Name,
		Mounted:     s.IsMounted,
		LastMount:   s.LastMount,
		LastUnmount: s.LastUnmount,
	}
}

func runCLI(command string, args []string) {
	// CLI commands connect to the daemon's API
	configPath := "/etc/naruko-guard/config.toml"
	if len(args) > 1 && (args[0] == "-config" || args[0] == "--config") {
		configPath = args[1]
		args = args[2:]
	}

	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error loading config: %v\n", err)
		os.Exit(1)
	}

	client := &cliClient{
		baseURL: "http://" + cfg.API.Listen,
		token:   cfg.API.Token,
	}

	switch command {
	case "mount":
		if len(args) < 1 {
			fmt.Fprintf(os.Stderr, "Usage: naruko-guard mount <serial>\n")
			os.Exit(1)
		}
		if err := client.mount(args[0]); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Mounted: %s\n", args[0])

	case "unmount":
		if len(args) < 1 {
			fmt.Fprintf(os.Stderr, "Usage: naruko-guard unmount <serial>\n")
			os.Exit(1)
		}
		if err := client.unmount(args[0]); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Unmounted: %s\n", args[0])

	case "status":
		if len(args) > 0 {
			status, err := client.diskStatus(args[0])
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
			printJSON(status)
		} else {
			status, err := client.status()
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
			printJSON(status)
		}

	case "disks":
		status, err := client.status()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		for _, d := range status.Disks {
			mounted := "unmounted"
			if d.Mounted {
				mounted = "mounted"
			}
			fmt.Printf("%s (%s) — %s\n", d.Serial, d.Name, mounted)
		}

	case "reset-alert":
		if err := client.resetAlert(); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		fmt.Println("Alert cleared")
	}
}
