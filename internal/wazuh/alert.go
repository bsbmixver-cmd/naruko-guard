package wazuh

import (
	"log/slog"
	"os"
)

// Writer writes Wazuh-compatible structured alerts via the existing slog logger.
// The slog JSONHandler outputs each log entry as a JSON line, which Wazuh
// reads via <localfile> with log_format=json. Wazuh custom rules match on
// the "source" and "event" fields.
type Writer struct {
	logger   *slog.Logger
	hostname string
	enabled  bool
}

// NewWriter creates a Writer. If enabled is false, WriteAlert is a no-op.
func NewWriter(logger *slog.Logger, enabled bool) *Writer {
	hostname, _ := os.Hostname()
	if enabled {
		logger.Info("wazuh integration: enabled", "log_format", "json")
	} else {
		logger.Info("wazuh integration: disabled")
	}
	return &Writer{
		logger:   logger,
		hostname: hostname,
		enabled:  enabled,
	}
}

// WriteAlert outputs a structured log entry that Wazuh can parse and match
// against naruko_rules.xml (rule 100100).
func (w *Writer) WriteAlert(detectionType, message, guardAction string, diskSerial, diskName string) {
	if !w.enabled {
		return
	}

	w.logger.Error("NARUKO_GUARD_ALERT",
		"source", "naruko-guard",
		"event", "ransomware_detected",
		slog.Group("detail",
			slog.String("detection_type", detectionType),
			slog.String("message", message),
			slog.String("hostname", w.hostname),
			slog.String("guard_action", guardAction),
			slog.String("disk_serial", diskSerial),
			slog.String("disk_name", diskName),
		),
	)

	w.logger.Info("wazuh alert written",
		"event", "ransomware_detected",
		"detection_type", detectionType)
}
