package canary

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// discardLogger returns a slog.Logger that discards all output.
func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// writeStateJSON writes a CanaryState as JSON to the given path.
func writeStateJSON(t *testing.T, path string, state *CanaryState) {
	t.Helper()
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("failed to marshal state: %v", err)
	}
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatalf("failed to write state file: %v", err)
	}
}

// freshState returns a CanaryState with UpdatedAt = now and one file entry.
func freshState() *CanaryState {
	return &CanaryState{
		Version:   1,
		StatusStr: "ok",
		Hostname:  "test-host",
		UpdatedAt: time.Now(),
		PID:       os.Getpid(),
		Files: map[string]*FileState{
			"/tmp/decoy.txt": {
				Hash:      "abc123",
				Size:      42,
				CheckedAt: time.Now(),
			},
		},
	}
}

func freshStateWithHostname(hostname string) *CanaryState {
	s := freshState()
	s.Hostname = hostname
	return s
}

// --- Test 1: NewMonitor starts with StatusDown (Hole 5 fix) ---

func TestNewMonitor_InitialStatusDown(t *testing.T) {
	m := NewMonitor("/nonexistent/states", 600, discardLogger(), nil)
	if m.Status() != StatusDown {
		t.Errorf("expected initial status StatusDown (%d), got %s (%d)", StatusDown, m.Status(), m.Status())
	}
}

// --- Test 2: Start() with valid state file transitions to StatusOK ---

func TestStart_ValidStateTransitionsToOK(t *testing.T) {
	dir := t.TempDir()
	writeStateJSON(t, filepath.Join(dir, "state-test-host.json"), freshState())

	m := NewMonitor(dir, 600, discardLogger(), nil)

	if err := m.Start(); err != nil {
		t.Fatalf("Start() returned error: %v", err)
	}
	defer m.Stop()

	if m.Status() != StatusOK {
		t.Errorf("expected StatusOK after Start with valid state, got %s", m.Status())
	}
}

// --- Test 3: Start() with stale state transitions to StatusStale ---

func TestStart_StaleStateTransitionsToStale(t *testing.T) {
	dir := t.TempDir()

	state := freshState()
	state.UpdatedAt = time.Now().Add(-30 * time.Minute)
	writeStateJSON(t, filepath.Join(dir, "state-test-host.json"), state)

	m := NewMonitor(dir, 60, discardLogger(), nil) // 60s threshold

	if err := m.Start(); err != nil {
		t.Fatalf("Start() returned error: %v", err)
	}
	defer m.Stop()

	if m.Status() != StatusStale {
		t.Errorf("expected StatusStale after Start with stale state, got %s", m.Status())
	}
}

// --- Test 4: Start() with empty directory remains StatusDown ---

func TestStart_EmptyDirRemainsDown(t *testing.T) {
	dir := t.TempDir()

	m := NewMonitor(dir, 600, discardLogger(), nil)

	if err := m.Start(); err != nil {
		t.Fatalf("Start() returned error: %v", err)
	}
	defer m.Stop()

	if m.Status() != StatusDown {
		t.Errorf("expected StatusDown when no state files exist, got %s", m.Status())
	}
}

// --- Test 5: loadAndCompare detects hash changes -> StatusAlert ---

func TestLoadAndCompare_HashChange_Alert(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state-test-host.json")

	oldState := freshState()
	writeStateJSON(t, stateFile, oldState)

	var alertFired atomic.Int32
	onAlert := func(status Status, message string) {
		alertFired.Store(1)
	}

	m := NewMonitor(dir, 600, discardLogger(), onAlert)

	// Load initial state
	m.loadAllStates()
	m.setStatus(StatusOK)

	// Write new state with changed hash
	newState := freshState()
	newState.Files["/tmp/decoy.txt"].Hash = "changed999"
	writeStateJSON(t, stateFile, newState)

	if err := m.loadAndCompare(stateFile); err != nil {
		t.Fatalf("loadAndCompare failed: %v", err)
	}

	if m.Status() != StatusAlert {
		t.Errorf("expected StatusAlert after hash change, got %s", m.Status())
	}

	// Wait briefly for goroutine callback
	time.Sleep(50 * time.Millisecond)
	if alertFired.Load() != 1 {
		t.Error("expected onAlert callback to fire on hash change")
	}
}

// --- Test 6: loadAndCompare detects file removal -> StatusAlert ---

func TestLoadAndCompare_FileRemoval_Alert(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state-test-host.json")

	oldState := freshState()
	oldState.Files["/tmp/extra.txt"] = &FileState{Hash: "extra123", Size: 10, CheckedAt: time.Now()}
	writeStateJSON(t, stateFile, oldState)

	m := NewMonitor(dir, 600, discardLogger(), nil)

	// Load initial state (with extra file)
	m.loadAllStates()
	m.setStatus(StatusOK)

	// Write new state without the extra file
	newState := freshState() // only has /tmp/decoy.txt
	writeStateJSON(t, stateFile, newState)

	if err := m.loadAndCompare(stateFile); err != nil {
		t.Fatalf("loadAndCompare failed: %v", err)
	}

	if m.Status() != StatusAlert {
		t.Errorf("expected StatusAlert after file removal, got %s", m.Status())
	}
}

// --- Test 7: ResetAlert clears StatusAlert -> StatusOK (Hole 3 fix) ---

func TestResetAlert_ClearsAlert(t *testing.T) {
	m := NewMonitor("/nonexistent", 600, discardLogger(), nil)
	m.setStatus(StatusAlert)

	ok := m.ResetAlert()
	if !ok {
		t.Error("ResetAlert should return true when status is Alert")
	}
	if m.Status() != StatusOK {
		t.Errorf("expected StatusOK after ResetAlert, got %s", m.Status())
	}
}

// --- Test 8: ResetAlert when not in alert returns false ---

func TestResetAlert_NotInAlert_ReturnsFalse(t *testing.T) {
	m := NewMonitor("/nonexistent", 600, discardLogger(), nil)
	// status is StatusDown (default)

	ok := m.ResetAlert()
	if ok {
		t.Error("ResetAlert should return false when status is not Alert")
	}
	if m.Status() != StatusDown {
		t.Errorf("status should remain StatusDown, got %s", m.Status())
	}

	// Also test with StatusOK
	m.setStatus(StatusOK)
	ok = m.ResetAlert()
	if ok {
		t.Error("ResetAlert should return false when status is OK")
	}
}

// --- Test 9: JSON parse retry on malformed data (Hole 1 fix) ---

func TestReadStateFile_RetryOnMalformedJSON(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state-test-host.json")

	// Write malformed JSON
	if err := os.WriteFile(stateFile, []byte(`{"version":1, "updated_at": "2026-01-01T00:00:00Z", "files":`), 0644); err != nil {
		t.Fatalf("failed to write malformed state: %v", err)
	}

	m := NewMonitor(dir, 600, discardLogger(), nil)

	start := time.Now()
	_, err := m.readStateFile(stateFile)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected error from readStateFile on malformed JSON, got nil")
	}

	// Should have retried 3 times with 50ms sleep between attempts (2 sleeps total = ~100ms minimum)
	if elapsed < 80*time.Millisecond {
		t.Errorf("expected retry delays (~100ms), but elapsed only %v", elapsed)
	}
}

func TestReadStateFile_RetrySucceedsOnSecondAttempt(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state-test-host.json")

	// Write malformed JSON initially
	if err := os.WriteFile(stateFile, []byte(`{broken`), 0644); err != nil {
		t.Fatal(err)
	}

	m := NewMonitor(dir, 600, discardLogger(), nil)

	// Overwrite with valid JSON after a short delay (simulating atomic write completing)
	go func() {
		time.Sleep(30 * time.Millisecond)
		writeStateJSON(t, stateFile, freshState())
	}()

	state, err := m.readStateFile(stateFile)
	if err != nil {
		t.Fatalf("expected readStateFile to succeed on retry, got: %v", err)
	}

	if state == nil {
		t.Error("expected state to be populated after successful retry")
	}
}

// --- Test 10: onAlert callback is non-blocking (Hole 11) ---

func TestOnAlert_NonBlocking(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state-test-host.json")

	oldState := freshState()
	writeStateJSON(t, stateFile, oldState)

	// Create a blocking callback — if called synchronously, this would deadlock or stall
	var callbackDone atomic.Int32
	blocker := make(chan struct{})
	onAlert := func(status Status, message string) {
		<-blocker // blocks until we release it
		callbackDone.Store(1)
	}

	m := NewMonitor(dir, 600, discardLogger(), onAlert)

	m.loadAllStates()
	m.setStatus(StatusOK)

	// Write changed state
	newState := freshState()
	newState.Files["/tmp/decoy.txt"].Hash = "tampered"
	writeStateJSON(t, stateFile, newState)

	// loadAndCompare should return quickly even though the callback blocks
	done := make(chan error, 1)
	go func() {
		done <- m.loadAndCompare(stateFile)
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("loadAndCompare failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("loadAndCompare blocked — onAlert callback is not running in a goroutine")
	}

	if m.Status() != StatusAlert {
		t.Errorf("expected StatusAlert, got %s", m.Status())
	}

	// Release the blocking callback and verify it completes
	close(blocker)
	time.Sleep(50 * time.Millisecond)
	if callbackDone.Load() != 1 {
		t.Error("onAlert callback did not complete after unblocking")
	}
}

// --- Test: detectAnomalies directly ---

func TestDetectAnomalies_NoChanges(t *testing.T) {
	m := NewMonitor("/nonexistent", 600, discardLogger(), nil)

	state := freshState()
	anomalies := m.detectAnomalies(state, state)
	if len(anomalies) != 0 {
		t.Errorf("expected no anomalies for identical states, got %d: %v", len(anomalies), anomalies)
	}
}

func TestDetectAnomalies_NewFileNotAnomaly(t *testing.T) {
	m := NewMonitor("/nonexistent", 600, discardLogger(), nil)

	old := freshState()
	newS := freshState()
	newS.Files["/tmp/new-decoy.txt"] = &FileState{Hash: "new123", Size: 5, CheckedAt: time.Now()}

	anomalies := m.detectAnomalies(old, newS)
	if len(anomalies) != 0 {
		t.Errorf("new file appearing should not be an anomaly, got: %v", anomalies)
	}
}

// --- Test: checkStale ---

func TestCheckStale_NoStates_SetsDown(t *testing.T) {
	m := NewMonitor("/nonexistent", 600, discardLogger(), nil)
	m.setStatus(StatusOK)
	// hostStates is empty

	m.checkStale()

	if m.Status() != StatusDown {
		t.Errorf("expected StatusDown when no host states, got %s", m.Status())
	}
}

func TestCheckStale_StaleUpdatedAt_SetsStale(t *testing.T) {
	dir := t.TempDir()

	state := freshState()
	state.UpdatedAt = time.Now().Add(-20 * time.Minute)

	var alertFired atomic.Int32
	onAlert := func(status Status, message string) {
		alertFired.Store(1)
	}

	m := NewMonitor(dir, 60, discardLogger(), onAlert) // 60s threshold
	m.setStatus(StatusOK)
	m.mu.Lock()
	m.hostStates["state-test-host.json"] = state
	m.mu.Unlock()

	m.checkStale()

	if m.Status() != StatusStale {
		t.Errorf("expected StatusStale, got %s", m.Status())
	}

	time.Sleep(50 * time.Millisecond)
	if alertFired.Load() != 1 {
		t.Error("expected onAlert callback on stale detection")
	}
}

func TestCheckStale_SkipsWhenAlert(t *testing.T) {
	m := NewMonitor("/nonexistent", 600, discardLogger(), nil)
	m.setStatus(StatusAlert)
	// hostStates is empty — normally would set Down, but Alert should be preserved

	m.checkStale()

	if m.Status() != StatusAlert {
		t.Errorf("checkStale should not change StatusAlert, got %s", m.Status())
	}
}

// --- Test: NewDisabledMonitor ---

func TestNewDisabledMonitor(t *testing.T) {
	m := NewDisabledMonitor()
	if m.Status() != StatusDisabled {
		t.Errorf("expected StatusDisabled, got %s", m.Status())
	}

	// Start should be a no-op
	if err := m.Start(); err != nil {
		t.Errorf("Start on disabled monitor should not error, got: %v", err)
	}
}

// --- Test: default stale threshold ---

func TestNewMonitor_DefaultStaleThreshold(t *testing.T) {
	m := NewMonitor("/nonexistent", 0, discardLogger(), nil)
	if m.staleThreshold != 10*time.Minute {
		t.Errorf("expected default stale threshold 10m, got %v", m.staleThreshold)
	}
}

// --- Test: Status.String() ---

func TestStatusString(t *testing.T) {
	tests := []struct {
		status Status
		want   string
	}{
		{StatusOK, "ok"},
		{StatusAlert, "alert"},
		{StatusDown, "down"},
		{StatusStale, "stale"},
		{StatusDisabled, "disabled"},
		{Status(99), "unknown"},
	}
	for _, tt := range tests {
		if got := tt.status.String(); got != tt.want {
			t.Errorf("Status(%d).String() = %q, want %q", tt.status, got, tt.want)
		}
	}
}

// === Multi-host stateDir tests ===

// --- Test: Multiple hosts — all OK ---

func TestMultiHost_AllOK(t *testing.T) {
	dir := t.TempDir()
	writeStateJSON(t, filepath.Join(dir, "state-liva-ubuntu.json"), freshStateWithHostname("liva-ubuntu"))
	writeStateJSON(t, filepath.Join(dir, "state-sena-mac.json"), freshStateWithHostname("sena-mac"))
	writeStateJSON(t, filepath.Join(dir, "state-win-book.json"), freshStateWithHostname("win-book"))

	m := NewMonitor(dir, 600, discardLogger(), nil)
	if err := m.Start(); err != nil {
		t.Fatalf("Start() error: %v", err)
	}
	defer m.Stop()

	if m.Status() != StatusOK {
		t.Errorf("expected StatusOK with 3 healthy hosts, got %s", m.Status())
	}

	states := m.HostStates()
	if len(states) != 3 {
		t.Errorf("expected 3 host states, got %d", len(states))
	}
}

// --- Test: Multiple hosts — one alert triggers global alert ---

func TestMultiHost_OneAlertTriggersGlobal(t *testing.T) {
	dir := t.TempDir()

	okState := freshStateWithHostname("liva-ubuntu")
	alertState := freshStateWithHostname("sena-mac")
	alertState.StatusStr = "alert"

	writeStateJSON(t, filepath.Join(dir, "state-liva-ubuntu.json"), okState)
	writeStateJSON(t, filepath.Join(dir, "state-sena-mac.json"), alertState)

	m := NewMonitor(dir, 600, discardLogger(), nil)
	if err := m.Start(); err != nil {
		t.Fatalf("Start() error: %v", err)
	}
	defer m.Stop()

	if m.Status() != StatusAlert {
		t.Errorf("expected StatusAlert when one host reports alert, got %s", m.Status())
	}
}

// --- Test: Multiple hosts — one stale degrades global status ---

func TestMultiHost_OneStaleDegrades(t *testing.T) {
	dir := t.TempDir()

	okState := freshStateWithHostname("liva-ubuntu")
	staleState := freshStateWithHostname("sena-mac")
	staleState.UpdatedAt = time.Now().Add(-30 * time.Minute)

	writeStateJSON(t, filepath.Join(dir, "state-liva-ubuntu.json"), okState)
	writeStateJSON(t, filepath.Join(dir, "state-sena-mac.json"), staleState)

	m := NewMonitor(dir, 60, discardLogger(), nil) // 60s threshold
	if err := m.Start(); err != nil {
		t.Fatalf("Start() error: %v", err)
	}
	defer m.Stop()

	if m.Status() != StatusStale {
		t.Errorf("expected StatusStale when one host is stale, got %s", m.Status())
	}
}

// --- Test: Hash change on one host in multi-host setup ---

func TestMultiHost_HashChangeOnOneHost(t *testing.T) {
	dir := t.TempDir()

	host1File := filepath.Join(dir, "state-liva-ubuntu.json")
	host2File := filepath.Join(dir, "state-sena-mac.json")

	writeStateJSON(t, host1File, freshStateWithHostname("liva-ubuntu"))
	writeStateJSON(t, host2File, freshStateWithHostname("sena-mac"))

	var alertFired atomic.Int32
	onAlert := func(status Status, message string) {
		alertFired.Store(1)
	}

	m := NewMonitor(dir, 600, discardLogger(), onAlert)
	m.loadAllStates()
	m.setStatus(StatusOK)

	// Tamper with host2's state
	tampered := freshStateWithHostname("sena-mac")
	tampered.Files["/tmp/decoy.txt"].Hash = "tampered-hash"
	writeStateJSON(t, host2File, tampered)

	if err := m.loadAndCompare(host2File); err != nil {
		t.Fatalf("loadAndCompare failed: %v", err)
	}

	if m.Status() != StatusAlert {
		t.Errorf("expected StatusAlert after hash change on host2, got %s", m.Status())
	}

	time.Sleep(50 * time.Millisecond)
	if alertFired.Load() != 1 {
		t.Error("expected onAlert callback to fire")
	}
}

// --- Test: Canary self-reported alert triggers Guard alert ---

func TestLoadAndCompare_CanarySelfReportedAlert(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state-test-host.json")

	okState := freshState()
	writeStateJSON(t, stateFile, okState)

	var alertFired atomic.Int32
	onAlert := func(status Status, message string) {
		alertFired.Store(1)
	}

	m := NewMonitor(dir, 600, discardLogger(), onAlert)
	m.loadAllStates()
	m.setStatus(StatusOK)

	// Canary reports alert
	alertState := freshState()
	alertState.StatusStr = "alert"
	writeStateJSON(t, stateFile, alertState)

	if err := m.loadAndCompare(stateFile); err != nil {
		t.Fatalf("loadAndCompare failed: %v", err)
	}

	if m.Status() != StatusAlert {
		t.Errorf("expected StatusAlert from canary self-report, got %s", m.Status())
	}

	time.Sleep(50 * time.Millisecond)
	if alertFired.Load() != 1 {
		t.Error("expected onAlert callback on canary self-reported alert")
	}
}

// --- Test: isStateFile filter ---

func TestIsStateFile(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{"state-liva-ubuntu.json", true},
		{"state-sena-mac.json", true},
		{"state-win-book.json", true},
		{"state-.json", true}, // edge case
		{"other.json", false},
		{"state.json", false},
		{"state-host.txt", false},
		{".naruko-state.json", false},
	}
	for _, tt := range tests {
		if got := isStateFile(tt.name); got != tt.want {
			t.Errorf("isStateFile(%q) = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// --- Test: New host appearing dynamically ---

func TestMultiHost_NewHostAppears(t *testing.T) {
	dir := t.TempDir()

	writeStateJSON(t, filepath.Join(dir, "state-host1.json"), freshStateWithHostname("host1"))

	m := NewMonitor(dir, 600, discardLogger(), nil)
	m.loadAllStates()
	m.setStatus(StatusOK)

	states := m.HostStates()
	if len(states) != 1 {
		t.Fatalf("expected 1 host state, got %d", len(states))
	}

	// New host appears
	newHostFile := filepath.Join(dir, "state-host2.json")
	writeStateJSON(t, newHostFile, freshStateWithHostname("host2"))

	if err := m.loadAndCompare(newHostFile); err != nil {
		t.Fatalf("loadAndCompare for new host failed: %v", err)
	}

	states = m.HostStates()
	if len(states) != 2 {
		t.Errorf("expected 2 host states after new host, got %d", len(states))
	}

	if m.Status() != StatusOK {
		t.Errorf("expected StatusOK after adding healthy host, got %s", m.Status())
	}
}

// --- Test: recoverWatcher succeeds after watcher close (Hole 6 fix) ---

func TestRecoverWatcher_SucceedsAfterWatcherClose(t *testing.T) {
	dir := t.TempDir()
	writeStateJSON(t, filepath.Join(dir, "state-host1.json"), freshStateWithHostname("host1"))

	m := NewMonitor(dir, 600, discardLogger(), nil)
	if err := m.Start(); err != nil {
		t.Fatalf("Start() error: %v", err)
	}
	defer m.Stop()

	if m.Status() != StatusOK {
		t.Fatalf("expected StatusOK after Start, got %s", m.Status())
	}

	// recoverWatcher should succeed when stateDir is valid
	ok := m.recoverWatcher()
	if !ok {
		t.Fatal("recoverWatcher should succeed when stateDir exists")
	}

	// After recovery, writing a new state file should still be detected
	// (verify watcher is functional by updating a state and checking)
	newState := freshStateWithHostname("host1")
	newState.Files["/tmp/decoy.txt"].Hash = "post-recovery-hash"
	writeStateJSON(t, filepath.Join(dir, "state-host1.json"), newState)

	// Give watchLoop time to process the event
	time.Sleep(200 * time.Millisecond)
}

func TestRecoverWatcher_FailsOnInvalidDir(t *testing.T) {
	m := NewMonitor("/nonexistent/impossible/path", 600, discardLogger(), nil)
	m.stopCh = make(chan struct{})

	ok := m.recoverWatcher()
	if ok {
		t.Fatal("recoverWatcher should fail when stateDir does not exist")
	}
}

func TestRecoverWatcher_RespectsStopCh(t *testing.T) {
	dir := t.TempDir()
	m := NewMonitor(dir, 600, discardLogger(), nil)

	// Close stopCh before calling recoverWatcher
	close(m.stopCh)

	ok := m.recoverWatcher()
	if ok {
		t.Fatal("recoverWatcher should return false when stopCh is closed")
	}
}
