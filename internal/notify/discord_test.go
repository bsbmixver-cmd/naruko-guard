package notify

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// ---------------------------------------------------------------------------
// 1. Rate limiting with EventType+Disk key (Hole 8 fix)
// ---------------------------------------------------------------------------

func TestRateLimit_SameTypeSameDisk_IsLimited(t *testing.T) {
	called := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called++
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	d := NewDiscord(srv.URL, 300, discardLogger())

	ev := Event{
		Type:      EventMountDenied,
		Disk:      "disk1",
		Message:   "test",
		Timestamp: time.Now(),
	}

	if err := d.Notify(ev); err != nil {
		t.Fatalf("first notify failed: %v", err)
	}
	if err := d.Notify(ev); err != nil {
		t.Fatalf("second notify failed: %v", err)
	}

	if called != 1 {
		t.Errorf("expected webhook to be called 1 time, got %d", called)
	}
}

func TestRateLimit_SameTypeDifferentDisk_NotLimited(t *testing.T) {
	called := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called++
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	d := NewDiscord(srv.URL, 300, discardLogger())

	ev1 := Event{
		Type:      EventMountDenied,
		Disk:      "disk1",
		Message:   "test",
		Timestamp: time.Now(),
	}
	ev2 := Event{
		Type:      EventMountDenied,
		Disk:      "disk2",
		Message:   "test",
		Timestamp: time.Now(),
	}

	if err := d.Notify(ev1); err != nil {
		t.Fatalf("notify disk1 failed: %v", err)
	}
	if err := d.Notify(ev2); err != nil {
		t.Fatalf("notify disk2 failed: %v", err)
	}

	if called != 2 {
		t.Errorf("expected webhook to be called 2 times, got %d", called)
	}
}

func TestRateLimit_DifferentTypeSameDisk_NotLimited(t *testing.T) {
	called := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called++
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	d := NewDiscord(srv.URL, 300, discardLogger())

	ev1 := Event{
		Type:      EventMountDenied,
		Disk:      "disk1",
		Message:   "test",
		Timestamp: time.Now(),
	}
	ev2 := Event{
		Type:      EventCanaryDown,
		Disk:      "disk1",
		Message:   "test",
		Timestamp: time.Now(),
	}

	if err := d.Notify(ev1); err != nil {
		t.Fatalf("notify mount_denied failed: %v", err)
	}
	if err := d.Notify(ev2); err != nil {
		t.Fatalf("notify canary_down failed: %v", err)
	}

	if called != 2 {
		t.Errorf("expected webhook to be called 2 times, got %d", called)
	}
}

func TestRateLimit_Concurrent(t *testing.T) {
	var mu sync.Mutex
	called := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		called++
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	d := NewDiscord(srv.URL, 300, discardLogger())

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ev := Event{
				Type:      EventMountDenied,
				Disk:      "disk1",
				Message:   "concurrent",
				Timestamp: time.Now(),
			}
			_ = d.Notify(ev)
		}()
	}
	wg.Wait()

	mu.Lock()
	c := called
	mu.Unlock()

	if c != 1 {
		t.Errorf("expected exactly 1 webhook call from 10 concurrent goroutines, got %d", c)
	}
}

// ---------------------------------------------------------------------------
// 2. Empty webhook URL returns nil (no-op)
// ---------------------------------------------------------------------------

func TestNotify_EmptyWebhookURL_ReturnsNil(t *testing.T) {
	d := NewDiscord("", 300, discardLogger())

	err := d.Notify(Event{
		Type:      EventMountDenied,
		Disk:      "disk1",
		Message:   "should be ignored",
		Timestamp: time.Now(),
	})

	if err != nil {
		t.Errorf("expected nil error for empty webhook URL, got: %v", err)
	}
}

// ---------------------------------------------------------------------------
// 3. colorForEvent
// ---------------------------------------------------------------------------

func TestColorForEvent(t *testing.T) {
	d := NewDiscord("", 0, discardLogger())

	tests := []struct {
		eventType EventType
		wantColor int
	}{
		// Red
		{EventMountDenied, 0xFF0000},
		{EventEmergencyUnmount, 0xFF0000},
		// Orange
		{EventCanaryDown, 0xFFA500},
		{EventCanaryStale, 0xFFA500},
		{EventIOTimeout, 0xFFA500},
		{EventMountFailed, 0xFFA500},
		{EventUnmountFailed, 0xFFA500},
		// Green
		{EventMountSuccess, 0x00FF00},
		{EventUnmountSuccess, 0x00FF00},
		{EventScheduleMount, 0x00FF00},
		{EventScheduleUnmount, 0x00FF00},
		// Gray (unknown)
		{EventType("unknown_event"), 0x808080},
	}

	for _, tt := range tests {
		t.Run(string(tt.eventType), func(t *testing.T) {
			got := d.colorForEvent(tt.eventType)
			if got != tt.wantColor {
				t.Errorf("colorForEvent(%s) = 0x%06X, want 0x%06X", tt.eventType, got, tt.wantColor)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 4. titleForEvent
// ---------------------------------------------------------------------------

func TestTitleForEvent(t *testing.T) {
	d := NewDiscord("", 0, discardLogger())

	tests := []struct {
		eventType EventType
		wantTitle string
	}{
		{EventMountDenied, "Mount Denied"},
		{EventEmergencyUnmount, "Emergency Unmount"},
		{EventScheduleMount, "Scheduled Mount"},
		{EventScheduleUnmount, "Scheduled Unmount"},
		{EventCanaryDown, "Canary Down"},
		{EventCanaryStale, "Canary Not Responding"},
		{EventIOTimeout, "I/O Timeout"},
		{EventMountSuccess, "Mount Success"},
		{EventUnmountSuccess, "Unmount Success"},
		{EventMountFailed, "Mount Failed"},
		{EventUnmountFailed, "Unmount Failed"},
		{EventType("unknown_event"), "Naruko Guard Event"},
	}

	for _, tt := range tests {
		t.Run(string(tt.eventType), func(t *testing.T) {
			got := d.titleForEvent(tt.eventType)
			if got != tt.wantTitle {
				t.Errorf("titleForEvent(%s) = %q, want %q", tt.eventType, got, tt.wantTitle)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 5. Payload structure (webhook capture)
// ---------------------------------------------------------------------------

func TestNotify_PayloadStructure(t *testing.T) {
	var capturedBody []byte
	var capturedContentType string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedContentType = r.Header.Get("Content-Type")
		var err error
		capturedBody, err = io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("failed to read request body: %v", err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	d := NewDiscord(srv.URL, 300, discardLogger())

	ts := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	ev := Event{
		Type:      EventMountDenied,
		Disk:      "mac_exp",
		Message:   "Unauthorized mount attempt",
		Timestamp: ts,
	}

	if err := d.Notify(ev); err != nil {
		t.Fatalf("notify failed: %v", err)
	}

	// Content-Type
	if capturedContentType != "application/json" {
		t.Errorf("Content-Type = %q, want %q", capturedContentType, "application/json")
	}

	// Parse payload
	var payload struct {
		Embeds []struct {
			Title       string `json:"title"`
			Description string `json:"description"`
			Color       int    `json:"color"`
			Timestamp   string `json:"timestamp"`
			Footer      struct {
				Text string `json:"text"`
			} `json:"footer"`
			Fields []struct {
				Name   string `json:"name"`
				Value  string `json:"value"`
				Inline bool   `json:"inline"`
			} `json:"fields"`
		} `json:"embeds"`
	}

	if err := json.Unmarshal(capturedBody, &payload); err != nil {
		t.Fatalf("failed to unmarshal payload: %v", err)
	}

	if len(payload.Embeds) != 1 {
		t.Fatalf("expected 1 embed, got %d", len(payload.Embeds))
	}

	embed := payload.Embeds[0]

	if embed.Title != "Mount Denied" {
		t.Errorf("title = %q, want %q", embed.Title, "Mount Denied")
	}
	if embed.Description != "Unauthorized mount attempt" {
		t.Errorf("description = %q, want %q", embed.Description, "Unauthorized mount attempt")
	}
	if embed.Color != 0xFF0000 {
		t.Errorf("color = 0x%06X, want 0x%06X", embed.Color, 0xFF0000)
	}
	if embed.Timestamp != ts.Format(time.RFC3339) {
		t.Errorf("timestamp = %q, want %q", embed.Timestamp, ts.Format(time.RFC3339))
	}
	if embed.Footer.Text != "Naruko Guard" {
		t.Errorf("footer.text = %q, want %q", embed.Footer.Text, "Naruko Guard")
	}

	// Disk field
	if len(embed.Fields) != 1 {
		t.Fatalf("expected 1 field, got %d", len(embed.Fields))
	}
	if embed.Fields[0].Name != "Disk" {
		t.Errorf("field name = %q, want %q", embed.Fields[0].Name, "Disk")
	}
	if embed.Fields[0].Value != "mac_exp" {
		t.Errorf("field value = %q, want %q", embed.Fields[0].Value, "mac_exp")
	}
	if !embed.Fields[0].Inline {
		t.Errorf("field inline = %v, want true", embed.Fields[0].Inline)
	}
}

func TestNotify_PayloadWithoutDisk_NoFields(t *testing.T) {
	var capturedBody []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		capturedBody, err = io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("failed to read request body: %v", err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	d := NewDiscord(srv.URL, 300, discardLogger())

	ev := Event{
		Type:      EventCanaryDown,
		Disk:      "",
		Message:   "canary is down",
		Timestamp: time.Now(),
	}

	if err := d.Notify(ev); err != nil {
		t.Fatalf("notify failed: %v", err)
	}

	var payload map[string]any
	if err := json.Unmarshal(capturedBody, &payload); err != nil {
		t.Fatalf("failed to unmarshal payload: %v", err)
	}

	embeds := payload["embeds"].([]any)
	embed := embeds[0].(map[string]any)

	if _, exists := embed["fields"]; exists {
		t.Errorf("expected no fields when Disk is empty, but fields key is present")
	}
}

func TestNotify_WebhookHTTPError_ReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	d := NewDiscord(srv.URL, 300, discardLogger())

	err := d.Notify(Event{
		Type:      EventMountDenied,
		Disk:      "disk1",
		Message:   "test",
		Timestamp: time.Now(),
	})

	if err == nil {
		t.Error("expected error for 500 response, got nil")
	}
}

// ---------------------------------------------------------------------------
// NewDiscord defaults
// ---------------------------------------------------------------------------

func TestNewDiscord_DefaultRateLimitSec(t *testing.T) {
	d := NewDiscord("http://example.com", 0, discardLogger())
	if d.rateLimitSec != 300 {
		t.Errorf("default rateLimitSec = %d, want 300", d.rateLimitSec)
	}
}
