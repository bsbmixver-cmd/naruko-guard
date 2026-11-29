package notify

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// 1. Subject formatting
// ---------------------------------------------------------------------------

func TestEmail_SubjectForEvent(t *testing.T) {
	e := NewEmail(EmailConfig{}, discardLogger())

	tests := []struct {
		event   Event
		wantSub string
	}{
		{Event{Type: EventMountDenied, Disk: "Backup1"}, "[naruko-guard] Mount Denied: Backup1"},
		{Event{Type: EventEmergencyUnmount, Disk: "Backup1"}, "[naruko-guard] EMERGENCY Unmount: Backup1"},
		{Event{Type: EventCanaryDown}, "[naruko-guard] Canary Down"},
		{Event{Type: EventMountSuccess, Disk: "disk1"}, "[naruko-guard] Mount Success: disk1"},
		{Event{Type: EventType("unknown")}, "[naruko-guard] Event"},
	}

	for _, tt := range tests {
		t.Run(string(tt.event.Type), func(t *testing.T) {
			got := e.subjectForEvent(tt.event)
			if got != tt.wantSub {
				t.Errorf("subjectForEvent(%s) = %q, want %q", tt.event.Type, got, tt.wantSub)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 2. Body formatting
// ---------------------------------------------------------------------------

func TestEmail_BodyForEvent(t *testing.T) {
	e := NewEmail(EmailConfig{}, discardLogger())

	ts := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	ev := Event{
		Type:      EventEmergencyUnmount,
		Disk:      "Backup1",
		Message:   "Canary anomaly detected",
		Timestamp: ts,
	}

	body := e.bodyForEvent(ev)

	if !strings.Contains(body, "Naruko Guard Notification") {
		t.Error("body missing header")
	}
	if !strings.Contains(body, "emergency_unmount") {
		t.Error("body missing event type")
	}
	if !strings.Contains(body, "Backup1") {
		t.Error("body missing disk name")
	}
	if !strings.Contains(body, "Canary anomaly detected") {
		t.Error("body missing message")
	}
	if !strings.Contains(body, "2026-11-29") {
		t.Error("body missing date")
	}
}

// ---------------------------------------------------------------------------
// 3. No-op when host or recipients empty
// ---------------------------------------------------------------------------

func TestEmail_NoopWhenEmpty(t *testing.T) {
	e := NewEmail(EmailConfig{Host: "", To: nil}, discardLogger())
	err := e.Notify(Event{Type: EventMountDenied, Message: "test", Timestamp: time.Now()})
	if err != nil {
		t.Errorf("expected nil error for empty config, got: %v", err)
	}
}

func TestEmail_NoopWhenNoRecipients(t *testing.T) {
	e := NewEmail(EmailConfig{Host: "smtp.example.com", To: []string{}}, discardLogger())
	err := e.Notify(Event{Type: EventMountDenied, Message: "test", Timestamp: time.Now()})
	if err != nil {
		t.Errorf("expected nil error for empty recipients, got: %v", err)
	}
}

// ---------------------------------------------------------------------------
// 4. Rate limiting
// ---------------------------------------------------------------------------

func TestEmail_RateLimit(t *testing.T) {
	// Can't test actual sending without SMTP server, but can test rate limit state
	e := NewEmail(EmailConfig{Host: "", To: nil, RateLimitSec: 300}, discardLogger())

	ev := Event{Type: EventMountDenied, Disk: "disk1", Timestamp: time.Now()}

	// First call: no-op (empty host), but rate limit key is NOT set for no-op
	_ = e.Notify(ev)

	// Verify lastSent is empty (no-op doesn't set rate limit)
	e.mu.Lock()
	count := len(e.lastSent)
	e.mu.Unlock()
	if count != 0 {
		t.Errorf("expected 0 rate limit entries for no-op, got %d", count)
	}
}

// ---------------------------------------------------------------------------
// 5. Defaults
// ---------------------------------------------------------------------------

func TestEmail_Defaults(t *testing.T) {
	e := NewEmail(EmailConfig{}, discardLogger())
	if e.rateLimitSec != 300 {
		t.Errorf("default rateLimitSec = %d, want 300", e.rateLimitSec)
	}
	if e.port != 587 {
		t.Errorf("default port = %d, want 587", e.port)
	}
}

// ---------------------------------------------------------------------------
// 6. Multi notifier
// ---------------------------------------------------------------------------

type mockNotifier struct {
	name     string
	calls    int
	mu       sync.Mutex
	lastEvent Event
}

func (m *mockNotifier) Name() string { return m.name }
func (m *mockNotifier) Notify(event Event) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	m.lastEvent = event
	return nil
}

func TestMulti_DispatchesToAll(t *testing.T) {
	n1 := &mockNotifier{name: "mock1"}
	n2 := &mockNotifier{name: "mock2"}

	multi := NewMulti(discardLogger(), n1, n2)

	ev := Event{Type: EventMountDenied, Disk: "disk1", Message: "test", Timestamp: time.Now()}
	if err := multi.Notify(ev); err != nil {
		t.Fatalf("multi notify failed: %v", err)
	}

	if n1.calls != 1 {
		t.Errorf("mock1 calls = %d, want 1", n1.calls)
	}
	if n2.calls != 1 {
		t.Errorf("mock2 calls = %d, want 1", n2.calls)
	}
}

func TestMulti_EmptyNotifiers(t *testing.T) {
	multi := NewMulti(discardLogger())
	ev := Event{Type: EventMountDenied, Message: "test", Timestamp: time.Now()}
	if err := multi.Notify(ev); err != nil {
		t.Errorf("expected nil error for empty notifiers, got: %v", err)
	}
}
