package notify

import (
	"context"
	"log/slog"
)

// Notifier sends event notifications through a specific channel.
type Notifier interface {
	Notify(event Event) error
	Name() string
}

// Multi dispatches events to multiple notifiers.
type Multi struct {
	notifiers []Notifier
	logger    *slog.Logger
}

func NewMulti(logger *slog.Logger, notifiers ...Notifier) *Multi {
	return &Multi{notifiers: notifiers, logger: logger}
}

func (m *Multi) Notify(event Event) error {
	_ = context.Background() // reserved for future cancellation
	var firstErr error
	for _, n := range m.notifiers {
		if err := n.Notify(event); err != nil {
			m.logger.Error("notifier failed", "notifier", n.Name(), "error", err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func (m *Multi) Name() string { return "multi" }
