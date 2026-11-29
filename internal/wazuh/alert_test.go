package wazuh

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestWriteAlert_Enabled(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))

	w := NewWriter(logger, true)
	w.WriteAlert("modified", "hash changed: /share/test.xlsx", "disk_disconnected", "WD-ABC", "Backup1")

	output := buf.String()

	// Should contain the alert log entry with Wazuh-matchable fields
	if !strings.Contains(output, `"source":"naruko-guard"`) {
		t.Errorf("missing source field in output: %s", output)
	}
	if !strings.Contains(output, `"event":"ransomware_detected"`) {
		t.Errorf("missing event field in output: %s", output)
	}
	if !strings.Contains(output, `"guard_action":"disk_disconnected"`) {
		t.Errorf("missing guard_action in output: %s", output)
	}
	if !strings.Contains(output, "wazuh alert written") {
		t.Errorf("missing confirmation log in output: %s", output)
	}
}

func TestWriteAlert_Disabled(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))

	w := NewWriter(logger, false)
	w.WriteAlert("modified", "hash changed", "disk_disconnected", "", "")

	output := buf.String()

	// Should only contain the "disabled" init log, no alert
	if strings.Contains(output, "ransomware_detected") {
		t.Errorf("disabled writer should not output alerts: %s", output)
	}
	if !strings.Contains(output, "disabled") {
		t.Errorf("should log disabled status: %s", output)
	}
}

func TestNewWriter_LogsInitStatus(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))

	NewWriter(logger, true)
	if !strings.Contains(buf.String(), "enabled") {
		t.Errorf("should log enabled status at init")
	}

	buf.Reset()
	NewWriter(logger, false)
	if !strings.Contains(buf.String(), "disabled") {
		t.Errorf("should log disabled status at init")
	}
}
