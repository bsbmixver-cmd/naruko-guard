package notify

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

type EventType string

const (
	EventMountDenied       EventType = "mount_denied"
	EventEmergencyUnmount  EventType = "emergency_unmount"
	EventScheduleMount     EventType = "schedule_mount"
	EventScheduleUnmount   EventType = "schedule_unmount"
	EventCanaryDown        EventType = "canary_down"
	EventCanaryStale       EventType = "canary_stale"
	EventIOTimeout         EventType = "io_timeout"
	EventMountSuccess      EventType = "mount_success"
	EventUnmountSuccess    EventType = "unmount_success"
	EventMountFailed       EventType = "mount_failed"
	EventUnmountFailed     EventType = "unmount_failed"
)

type Event struct {
	Type      EventType `json:"type"`
	Disk      string    `json:"disk,omitempty"`
	Message   string    `json:"message"`
	Timestamp time.Time `json:"timestamp"`
}

type Discord struct {
	webhookURL   string
	rateLimitSec int
	logger       *slog.Logger

	mu           sync.Mutex
	lastSent     map[string]time.Time // FIX穴8: keyed by EventType+Disk
}

func NewDiscord(webhookURL string, rateLimitSec int, logger *slog.Logger) *Discord {
	if rateLimitSec == 0 {
		rateLimitSec = 300
	}
	return &Discord{
		webhookURL:   webhookURL,
		rateLimitSec: rateLimitSec,
		logger:       logger,
		lastSent:     make(map[string]time.Time),
	}
}

func (d *Discord) Name() string { return "discord" }

func (d *Discord) Notify(event Event) error {
	if d.webhookURL == "" {
		return nil
	}

	// FIX穴8: Rate limiting keyed by EventType + Disk
	rateLimitKey := string(event.Type) + "|" + event.Disk
	d.mu.Lock()
	if last, ok := d.lastSent[rateLimitKey]; ok {
		if time.Since(last) < time.Duration(d.rateLimitSec)*time.Second {
			d.mu.Unlock()
			d.logger.Debug("discord notification rate limited", "type", event.Type, "disk", event.Disk)
			return nil
		}
	}
	d.lastSent[rateLimitKey] = time.Now()
	d.mu.Unlock()

	color := d.colorForEvent(event.Type)
	title := d.titleForEvent(event.Type)

	payload := map[string]any{
		"embeds": []map[string]any{
			{
				"title":       title,
				"description": event.Message,
				"color":       color,
				"timestamp":   event.Timestamp.Format(time.RFC3339),
				"footer": map[string]string{
					"text": "Naruko Guard",
				},
			},
		},
	}

	if event.Disk != "" {
		payload["embeds"].([]map[string]any)[0]["fields"] = []map[string]any{
			{"name": "Disk", "value": event.Disk, "inline": true},
		}
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("failed to marshal discord payload: %w", err)
	}

	resp, err := http.Post(d.webhookURL, "application/json", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("discord webhook failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		return fmt.Errorf("discord webhook returned %d", resp.StatusCode)
	}

	d.logger.Info("discord notification sent", "type", event.Type)
	return nil
}

func (d *Discord) colorForEvent(t EventType) int {
	switch t {
	case EventMountDenied, EventEmergencyUnmount:
		return 0xFF0000 // Red
	case EventCanaryDown, EventCanaryStale, EventIOTimeout, EventMountFailed, EventUnmountFailed:
		return 0xFFA500 // Orange
	case EventMountSuccess, EventUnmountSuccess, EventScheduleMount, EventScheduleUnmount:
		return 0x00FF00 // Green
	default:
		return 0x808080 // Gray
	}
}

func (d *Discord) titleForEvent(t EventType) string {
	switch t {
	case EventMountDenied:
		return "Mount Denied"
	case EventEmergencyUnmount:
		return "Emergency Unmount"
	case EventScheduleMount:
		return "Scheduled Mount"
	case EventScheduleUnmount:
		return "Scheduled Unmount"
	case EventCanaryDown:
		return "Canary Down"
	case EventCanaryStale:
		return "Canary Not Responding"
	case EventIOTimeout:
		return "I/O Timeout"
	case EventMountSuccess:
		return "Mount Success"
	case EventUnmountSuccess:
		return "Unmount Success"
	case EventMountFailed:
		return "Mount Failed"
	case EventUnmountFailed:
		return "Unmount Failed"
	default:
		return "Naruko Guard Event"
	}
}
