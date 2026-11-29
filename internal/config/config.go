package config

import (
	"fmt"
	"os"

	"github.com/BurntSushi/toml"
)

type Config struct {
	General  GeneralConfig    `toml:"general"`
	API      APIConfig        `toml:"api"`
	Canary   CanaryConfig     `toml:"canary"`
	Email    EmailConfig      `toml:"email"`
	Discord  DiscordConfig    `toml:"discord"`
	Wazuh    WazuhConfig      `toml:"wazuh"`
	Disk     []DiskConfig     `toml:"disk"`
	Schedule []ScheduleConfig `toml:"schedule"`
	IOGuard  IOGuardConfig    `toml:"io_guard"`
}

type GeneralConfig struct {
	LogFile  string `toml:"log_file"`
	LogLevel string `toml:"log_level"`
}

type APIConfig struct {
	Listen string `toml:"listen"`
	Token  string `toml:"token"`
}

type CanaryConfig struct {
	Enabled           bool   `toml:"enabled"`
	StateDir          string `toml:"state_dir"`
	StaleThresholdSec int    `toml:"stale_threshold_sec"`
}

type EmailConfig struct {
	Enabled      bool     `toml:"enabled"`
	SMTPHost     string   `toml:"smtp_host"`
	SMTPPort     int      `toml:"smtp_port"`
	Username     string   `toml:"username"`
	Password     string   `toml:"password"`
	From         string   `toml:"from"`
	To           []string `toml:"to"`
	RateLimitSec int      `toml:"rate_limit_sec"`
}

type DiscordConfig struct {
	Enabled      bool   `toml:"enabled"`
	WebhookURL   string `toml:"webhook_url"`
	RateLimitSec int    `toml:"rate_limit_sec"`
}

type DiskConfig struct {
	Serial     string `toml:"serial"`
	VolumeUUID string `toml:"volume_uuid"`
	Name       string `toml:"name"`
}

// DiskID returns the identifier used as the map key (serial or volume_uuid)
func (d DiskConfig) DiskID() string {
	if d.Serial != "" {
		return d.Serial
	}
	return d.VolumeUUID
}

type ScheduleConfig struct {
	Disk      string `toml:"disk"`
	MountAt   string `toml:"mount_at"`
	UnmountAt string `toml:"unmount_at"`
	Weekdays  []int  `toml:"weekdays"`
}

type IOGuardConfig struct {
	TimeoutSec      int `toml:"timeout_sec"`
	PollIntervalSec int `toml:"poll_interval_sec"`
}

type WazuhConfig struct {
	Enabled   bool   `toml:"enabled"`
	LogFormat string `toml:"log_format"`
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read config: %w", err)
	}

	cfg := &Config{
		General: GeneralConfig{
			LogFile:  "/var/log/naruko-guard/guard.log",
			LogLevel: "info",
		},
		API: APIConfig{
			Listen: "127.0.0.1:19840",
		},
		Canary: CanaryConfig{
			Enabled:           true,
			StaleThresholdSec: 600,
		},
		Email: EmailConfig{
			Enabled:      true,
			SMTPPort:     587,
			RateLimitSec: 300,
		},
		Discord: DiscordConfig{
			Enabled:      false,
			RateLimitSec: 300,
		},
		Wazuh: WazuhConfig{
			Enabled:   false,
			LogFormat: "json",
		},
		IOGuard: IOGuardConfig{
			TimeoutSec:      300,
			PollIntervalSec: 10,
		},
	}

	if err := toml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("failed to parse config: %w", err)
	}

	if err := cfg.validate(); err != nil {
		return nil, err
	}

	return cfg, nil
}

func (c *Config) validate() error {
	if len(c.Disk) == 0 {
		return fmt.Errorf("at least one [[disk]] entry is required")
	}
	for i, d := range c.Disk {
		if d.Serial == "" && d.VolumeUUID == "" {
			return fmt.Errorf("disk[%d]: serial or volume_uuid is required", i)
		}
	}
	if c.Canary.Enabled && c.Canary.StateDir == "" {
		return fmt.Errorf("canary.state_dir is required when canary is enabled")
	}
	if c.API.Token == "" {
		return fmt.Errorf("api.token is required")
	}
	return nil
}

func (c *Config) FindDisk(id string) *DiskConfig {
	for i := range c.Disk {
		if c.Disk[i].DiskID() == id {
			return &c.Disk[i]
		}
	}
	return nil
}
