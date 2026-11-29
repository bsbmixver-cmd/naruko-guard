package schedule

import (
	"fmt"
	"log/slog"
	"sync"
	"time"
)

type Action int

const (
	ActionMount Action = iota
	ActionUnmount
)

func (a Action) String() string {
	if a == ActionMount {
		return "mount"
	}
	return "unmount"
}

type Entry struct {
	DiskSerial string
	MountAt    string // "HH:MM"
	UnmountAt  string // "HH:MM"
	Weekdays   []int  // 0=Sunday, 6=Saturday
}

type ExecuteFunc func(action Action, diskSerial string) error

type Scheduler struct {
	entries  []Entry
	execute  ExecuteFunc
	logger   *slog.Logger

	mu       sync.Mutex
	executed map[string]bool // "YYYY-MM-DD|serial|action" -> true
	stopCh   chan struct{}
}

func New(entries []Entry, execute ExecuteFunc, logger *slog.Logger) *Scheduler {
	return &Scheduler{
		entries:  entries,
		execute:  execute,
		logger:   logger,
		executed: make(map[string]bool),
		stopCh:   make(chan struct{}),
	}
}

func (s *Scheduler) Start() {
	go s.loop()
	s.logger.Info("scheduler started", "entries", len(s.entries))
}

func (s *Scheduler) Stop() {
	close(s.stopCh)
}

func (s *Scheduler) loop() {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			s.check()
		case <-s.stopCh:
			return
		}
	}
}

func (s *Scheduler) check() {
	now := time.Now()
	currentTime := fmt.Sprintf("%02d:%02d", now.Hour(), now.Minute())
	currentWeekday := int(now.Weekday())
	dateKey := now.Format("2006-01-02")

	// Clean old execution flags (keep only today)
	s.cleanExecuted(dateKey)

	for _, entry := range s.entries {
		if !weekdayMatch(currentWeekday, entry.Weekdays) {
			continue
		}

		if entry.MountAt == currentTime {
			key := fmt.Sprintf("%s|%s|mount", dateKey, entry.DiskSerial)
			if !s.wasExecuted(key) {
				s.markExecuted(key)
				go s.executeAction(ActionMount, entry.DiskSerial)
			}
		}

		if entry.UnmountAt == currentTime {
			key := fmt.Sprintf("%s|%s|unmount", dateKey, entry.DiskSerial)
			if !s.wasExecuted(key) {
				s.markExecuted(key)
				go s.executeAction(ActionUnmount, entry.DiskSerial)
			}
		}
	}
}

func (s *Scheduler) executeAction(action Action, diskSerial string) {
	s.logger.Info("schedule executing", "action", action, "disk", diskSerial)
	if err := s.execute(action, diskSerial); err != nil {
		s.logger.Error("schedule execution failed", "action", action, "disk", diskSerial, "error", err)
	}
}

func (s *Scheduler) wasExecuted(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.executed[key]
}

func (s *Scheduler) markExecuted(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.executed[key] = true
}

func (s *Scheduler) cleanExecuted(todayKey string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key := range s.executed {
		if len(key) >= 10 && key[:10] != todayKey {
			delete(s.executed, key)
		}
	}
}

func weekdayMatch(current int, allowed []int) bool {
	if len(allowed) == 0 {
		return true // empty means every day
	}
	for _, d := range allowed {
		if d == current {
			return true
		}
	}
	return false
}
