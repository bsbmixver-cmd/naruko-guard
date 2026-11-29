package canary

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

type Status int

const (
	StatusOK       Status = iota // Normal
	StatusAlert                  // Anomaly detected
	StatusDown                   // Canary process not running
	StatusStale                  // Canary not responding (updated_at stale)
	StatusDisabled               // Canary monitoring disabled
)

func (s Status) String() string {
	switch s {
	case StatusOK:
		return "ok"
	case StatusAlert:
		return "alert"
	case StatusDown:
		return "down"
	case StatusStale:
		return "stale"
	case StatusDisabled:
		return "disabled"
	default:
		return "unknown"
	}
}

// CanaryState mirrors the state.json structure written by naruko canary
type CanaryState struct {
	Version   int                   `json:"version"`
	StatusStr string                `json:"status"`
	Hostname  string                `json:"hostname"`
	UpdatedAt time.Time             `json:"updated_at"`
	PID       int                   `json:"pid,omitempty"`
	Files     map[string]*FileState `json:"files"`
}

type FileState struct {
	Hash      string    `json:"hash"`
	Size      int64     `json:"size"`
	Atime     time.Time `json:"atime,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
}

type AlertCallback func(status Status, message string)

// stateFilePattern matches state-*.json files in the stateDir
const stateFilePattern = "state-*.json"

type Monitor struct {
	stateDir       string
	staleThreshold time.Duration
	logger         *slog.Logger
	onAlert        AlertCallback

	mu         sync.RWMutex
	status     Status
	hostStates map[string]*CanaryState // key = filename (e.g. "state-liva-ubuntu.json")
	watcher    *fsnotify.Watcher
	stopCh     chan struct{}
}

func NewMonitor(stateDir string, staleThresholdSec int, logger *slog.Logger, onAlert AlertCallback) *Monitor {
	threshold := time.Duration(staleThresholdSec) * time.Second
	if threshold == 0 {
		threshold = 10 * time.Minute
	}
	return &Monitor{
		stateDir:       stateDir,
		staleThreshold: threshold,
		logger:         logger,
		onAlert:        onAlert,
		status:         StatusDown, // FIX穴5: Start as Down until verified
		hostStates:     make(map[string]*CanaryState),
		stopCh:         make(chan struct{}),
	}
}

func NewDisabledMonitor() *Monitor {
	return &Monitor{
		status:     StatusDisabled,
		hostStates: make(map[string]*CanaryState),
	}
}

func (m *Monitor) Status() Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.status
}

// HostStates returns a snapshot of all tracked host states
func (m *Monitor) HostStates() map[string]*CanaryState {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make(map[string]*CanaryState, len(m.hostStates))
	for k, v := range m.hostStates {
		result[k] = v
	}
	return result
}

// FIX穴3: ResetAlert clears alert status back to OK (requires manual action)
func (m *Monitor) ResetAlert() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.status == StatusAlert {
		m.status = StatusOK
		return true
	}
	return false
}

func (m *Monitor) Start() error {
	if m.status == StatusDisabled {
		return nil
	}

	// Load all existing state-*.json files in the directory
	m.loadAllStates()

	// Determine initial aggregate status
	m.mu.Lock()
	if len(m.hostStates) == 0 {
		// No state files found — remain Down
		m.logger.Warn("no state files found in directory", "dir", m.stateDir)
	} else {
		m.status = m.aggregateStatusLocked()
		m.logger.Info("canary states loaded at startup",
			"hosts", len(m.hostStates), "status", m.status.String())
	}
	m.mu.Unlock()

	// Start fsnotify watcher on the directory
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("failed to create fsnotify watcher: %w", err)
	}
	m.watcher = watcher

	// Ensure directory exists
	if err := os.MkdirAll(m.stateDir, 0755); err != nil {
		return fmt.Errorf("failed to create state directory: %w", err)
	}

	if err := watcher.Add(m.stateDir); err != nil {
		return fmt.Errorf("failed to watch state directory: %w", err)
	}

	go m.watchLoop()
	go m.staleChecker()

	m.logger.Info("canary monitor started", "state_dir", m.stateDir, "stale_threshold", m.staleThreshold)
	return nil
}

func (m *Monitor) Stop() {
	if m.status == StatusDisabled {
		return
	}
	close(m.stopCh)
	if m.watcher != nil {
		m.watcher.Close()
	}
}

// isStateFile checks if a filename matches the state-*.json pattern
func isStateFile(name string) bool {
	base := filepath.Base(name)
	return strings.HasPrefix(base, "state-") && strings.HasSuffix(base, ".json")
}

func (m *Monitor) watchLoop() {
	for {
		select {
		case event, ok := <-m.watcher.Events:
			if !ok {
				// FIX穴6: Watcher closed unexpectedly — attempt recovery
				if m.recoverWatcher() {
					continue
				}
				return
			}
			if event.Has(fsnotify.Write) || event.Has(fsnotify.Create) {
				if isStateFile(event.Name) {
					if err := m.loadAndCompare(event.Name); err != nil {
						m.logger.Error("failed to load/compare state", "file", event.Name, "error", err)
					}
				}
			}
		case err, ok := <-m.watcher.Errors:
			if !ok {
				// FIX穴6: Error channel closed — attempt recovery
				if m.recoverWatcher() {
					continue
				}
				return
			}
			m.logger.Error("fsnotify error", "error", err)
		case <-m.stopCh:
			return
		}
	}
}

// FIX穴6: recoverWatcher attempts to recreate the fsnotify watcher up to 3 times.
// Returns true if recovery succeeded and watchLoop should continue.
func (m *Monitor) recoverWatcher() bool {
	const maxRetries = 3
	for i := 1; i <= maxRetries; i++ {
		m.logger.Warn("fsnotify watcher lost, attempting recovery", "attempt", i)
		time.Sleep(time.Duration(i) * time.Second) // backoff: 1s, 2s, 3s

		select {
		case <-m.stopCh:
			return false
		default:
		}

		watcher, err := fsnotify.NewWatcher()
		if err != nil {
			m.logger.Error("failed to create new watcher", "attempt", i, "error", err)
			continue
		}
		if err := watcher.Add(m.stateDir); err != nil {
			m.logger.Error("failed to watch state directory", "attempt", i, "error", err)
			watcher.Close()
			continue
		}

		m.mu.Lock()
		m.watcher = watcher
		m.mu.Unlock()

		m.logger.Info("fsnotify watcher recovered", "attempt", i)
		return true
	}

	m.logger.Error("fsnotify watcher recovery failed after all retries — falling back to staleChecker only")
	return false
}

func (m *Monitor) staleChecker() {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			m.checkStale()
		case <-m.stopCh:
			return
		}
	}
}

func (m *Monitor) checkStale() {
	m.mu.RLock()
	currentStatus := m.status
	states := make(map[string]*CanaryState, len(m.hostStates))
	for k, v := range m.hostStates {
		states[k] = v
	}
	m.mu.RUnlock()

	if currentStatus == StatusDisabled || currentStatus == StatusAlert {
		return
	}

	if len(states) == 0 {
		m.setStatus(StatusDown)
		return
	}

	localHostname, _ := os.Hostname()

	for name, state := range states {
		if time.Since(state.UpdatedAt) > m.staleThreshold {
			if currentStatus != StatusStale {
				m.setStatus(StatusStale)
				// FIX穴11: Fire alert callback in goroutine to not block
				if m.onAlert != nil {
					msg := fmt.Sprintf("Canary %s state not updated for %s (last: %s)",
						state.Hostname, m.staleThreshold, state.UpdatedAt.Format(time.RFC3339))
					go m.onAlert(StatusStale, msg)
				}
			}
			return
		}

		// PID check is only meaningful for the local host.
		// Remote hosts' PIDs are unrelated to processes on this machine.
		if state.PID > 0 && state.Hostname == localHostname {
			process, err := os.FindProcess(state.PID)
			if err != nil || process.Signal(nil) != nil {
				if currentStatus != StatusDown {
					m.setStatus(StatusDown)
					if m.onAlert != nil {
						msg := fmt.Sprintf("Canary process (PID %d) on %s not found (file: %s)",
							state.PID, state.Hostname, name)
						go m.onAlert(StatusDown, msg)
					}
				}
				return
			}
		}
	}
}

// loadAllStates loads all state-*.json files from stateDir
func (m *Monitor) loadAllStates() {
	matches, err := filepath.Glob(filepath.Join(m.stateDir, stateFilePattern))
	if err != nil {
		m.logger.Warn("failed to glob state files", "error", err)
		return
	}

	for _, f := range matches {
		state, err := m.readStateFile(f)
		if err != nil {
			m.logger.Warn("failed to load state file", "file", f, "error", err)
			continue
		}
		m.mu.Lock()
		m.hostStates[filepath.Base(f)] = state
		m.mu.Unlock()
		m.logger.Info("loaded canary state",
			"file", filepath.Base(f), "hostname", state.Hostname, "status", state.StatusStr)
	}
}

// FIX穴1: readStateFile with retry for partial JSON reads (atomic write race)
func (m *Monitor) readStateFile(filePath string) (*CanaryState, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		data, err := os.ReadFile(filePath)
		if err != nil {
			return nil, err
		}

		var state CanaryState
		if err := json.Unmarshal(data, &state); err != nil {
			lastErr = fmt.Errorf("failed to parse %s (attempt %d): %w", filepath.Base(filePath), attempt+1, err)
			if attempt < 2 {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			return nil, lastErr
		}

		return &state, nil
	}
	return nil, lastErr
}

func (m *Monitor) loadAndCompare(filePath string) error {
	fileName := filepath.Base(filePath)

	m.mu.RLock()
	oldState := m.hostStates[fileName]
	m.mu.RUnlock()

	newState, err := m.readStateFile(filePath)
	if err != nil {
		return err
	}

	m.mu.Lock()
	m.hostStates[fileName] = newState
	m.mu.Unlock()

	if oldState == nil {
		// First time seeing this host — just store, no comparison
		m.logger.Info("new canary host detected",
			"file", fileName, "hostname", newState.Hostname)
		m.updateAggregateStatus()
		return nil
	}

	// Check if Canary itself reports alert
	if newState.StatusStr == "alert" {
		m.setStatus(StatusAlert)
		msg := fmt.Sprintf("Canary on %s reports alert status", newState.Hostname)
		m.logger.Error("canary self-reported alert", "file", fileName, "hostname", newState.Hostname)
		if m.onAlert != nil {
			go m.onAlert(StatusAlert, msg)
		}
		return nil
	}

	// Compare file hashes to detect anomalies (independent verification by Guard)
	anomalies := m.detectAnomalies(oldState, newState)
	if len(anomalies) > 0 {
		m.setStatus(StatusAlert)
		msg := fmt.Sprintf("Canary on %s: %d anomalies detected:", newState.Hostname, len(anomalies))
		for _, a := range anomalies {
			msg += "\n  - " + a
		}
		m.logger.Error("canary alert", "file", fileName, "anomalies", anomalies)
		// FIX穴11: Fire alert callback in goroutine to not block watchLoop
		if m.onAlert != nil {
			go m.onAlert(StatusAlert, msg)
		}
	} else {
		m.updateAggregateStatus()
	}

	return nil
}

func (m *Monitor) detectAnomalies(old, new *CanaryState) []string {
	var anomalies []string

	// Check for hash changes (file tampering)
	for path, newFile := range new.Files {
		oldFile, exists := old.Files[path]
		if !exists {
			// New file appeared — could be normal if canary added a new target
			continue
		}
		if oldFile.Hash != newFile.Hash {
			anomalies = append(anomalies, fmt.Sprintf("hash changed: %s (old=%s new=%s)", path, oldFile.Hash, newFile.Hash))
		}
	}

	// Check for deleted files (decoy removed)
	for path := range old.Files {
		if _, exists := new.Files[path]; !exists {
			anomalies = append(anomalies, fmt.Sprintf("file removed: %s", path))
		}
	}

	return anomalies
}

// updateAggregateStatus recalculates the global status from all host states
func (m *Monitor) updateAggregateStatus() {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Don't downgrade from Alert — requires manual ResetAlert
	if m.status == StatusAlert {
		return
	}

	m.status = m.aggregateStatusLocked()
}

// aggregateStatusLocked computes aggregate status. Caller must hold m.mu.
func (m *Monitor) aggregateStatusLocked() Status {
	if len(m.hostStates) == 0 {
		return StatusDown
	}

	allOK := true
	for _, state := range m.hostStates {
		// Check if Canary reports alert
		if state.StatusStr == "alert" {
			return StatusAlert
		}
		// Check staleness
		if time.Since(state.UpdatedAt) > m.staleThreshold {
			allOK = false
		}
		// Check if Canary reports down
		if state.StatusStr == "down" {
			allOK = false
		}
	}

	if allOK {
		return StatusOK
	}
	return StatusStale
}

func (m *Monitor) setStatus(s Status) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status = s
}
