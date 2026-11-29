package notify

import (
	"fmt"
	"log/slog"
	"net/smtp"
	"strings"
	"sync"
	"time"
)

type Email struct {
	host         string
	port         int
	username     string
	password     string
	from         string
	to           []string
	rateLimitSec int
	logger       *slog.Logger

	mu       sync.Mutex
	lastSent map[string]time.Time
}

type EmailConfig struct {
	Host         string
	Port         int
	Username     string
	Password     string
	From         string
	To           []string
	RateLimitSec int
}

func NewEmail(cfg EmailConfig, logger *slog.Logger) *Email {
	if cfg.RateLimitSec == 0 {
		cfg.RateLimitSec = 300
	}
	if cfg.Port == 0 {
		cfg.Port = 587
	}
	return &Email{
		host:         cfg.Host,
		port:         cfg.Port,
		username:     cfg.Username,
		password:     cfg.Password,
		from:         cfg.From,
		to:           cfg.To,
		rateLimitSec: cfg.RateLimitSec,
		logger:       logger,
		lastSent:     make(map[string]time.Time),
	}
}

func (e *Email) Name() string { return "email" }

func (e *Email) Notify(event Event) error {
	if len(e.to) == 0 || e.host == "" {
		return nil
	}

	// Rate limiting (same logic as Discord)
	rateLimitKey := string(event.Type) + "|" + event.Disk
	e.mu.Lock()
	if last, ok := e.lastSent[rateLimitKey]; ok {
		if time.Since(last) < time.Duration(e.rateLimitSec)*time.Second {
			e.mu.Unlock()
			e.logger.Debug("email notification rate limited", "type", event.Type, "disk", event.Disk)
			return nil
		}
	}
	e.lastSent[rateLimitKey] = time.Now()
	e.mu.Unlock()

	subject := e.subjectForEvent(event)
	body := e.bodyForEvent(event)

	msg := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nDate: %s\r\n\r\n%s",
		e.from,
		strings.Join(e.to, ", "),
		subject,
		event.Timestamp.Format(time.RFC1123Z),
		body,
	)

	addr := fmt.Sprintf("%s:%d", e.host, e.port)
	auth := smtp.PlainAuth("", e.username, e.password, e.host)

	if err := smtp.SendMail(addr, auth, e.from, e.to, []byte(msg)); err != nil {
		return fmt.Errorf("email send failed: %w", err)
	}

	e.logger.Info("email notification sent", "type", event.Type, "to", e.to)
	return nil
}

func (e *Email) subjectForEvent(event Event) string {
	diskInfo := ""
	if event.Disk != "" {
		diskInfo = ": " + event.Disk
	}

	switch event.Type {
	case EventMountDenied:
		return fmt.Sprintf("[naruko-guard] Mount Denied%s", diskInfo)
	case EventEmergencyUnmount:
		return fmt.Sprintf("[naruko-guard] EMERGENCY Unmount%s", diskInfo)
	case EventScheduleMount:
		return fmt.Sprintf("[naruko-guard] Scheduled Mount%s", diskInfo)
	case EventScheduleUnmount:
		return fmt.Sprintf("[naruko-guard] Scheduled Unmount%s", diskInfo)
	case EventCanaryDown:
		return fmt.Sprintf("[naruko-guard] Canary Down%s", diskInfo)
	case EventCanaryStale:
		return fmt.Sprintf("[naruko-guard] Canary Not Responding%s", diskInfo)
	case EventIOTimeout:
		return fmt.Sprintf("[naruko-guard] I/O Timeout%s", diskInfo)
	case EventMountSuccess:
		return fmt.Sprintf("[naruko-guard] Mount Success%s", diskInfo)
	case EventUnmountSuccess:
		return fmt.Sprintf("[naruko-guard] Unmount Success%s", diskInfo)
	case EventMountFailed:
		return fmt.Sprintf("[naruko-guard] Mount Failed%s", diskInfo)
	case EventUnmountFailed:
		return fmt.Sprintf("[naruko-guard] Unmount Failed%s", diskInfo)
	default:
		return fmt.Sprintf("[naruko-guard] Event%s", diskInfo)
	}
}

func (e *Email) bodyForEvent(event Event) string {
	var sb strings.Builder
	sb.WriteString("Naruko Guard Notification\n")
	sb.WriteString("========================\n\n")
	sb.WriteString(fmt.Sprintf("Event: %s\n", event.Type))
	if event.Disk != "" {
		sb.WriteString(fmt.Sprintf("Disk:  %s\n", event.Disk))
	}
	sb.WriteString(fmt.Sprintf("Time:  %s\n\n", event.Timestamp.Format("2006-01-02 15:04:05")))
	sb.WriteString(event.Message)
	sb.WriteString("\n")
	return sb.String()
}
