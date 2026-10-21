package telemetry

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

func TestNewLoggerRedactsSensitiveKeys(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	log := NewLogger(LogOptions{Format: LogFormatJSON, Writer: &buf, Level: slog.LevelDebug})
	log.Info("connecting", "url", "https://litellm.local", "apiKey", "sk-123", "Authorization", "Bearer abc",
		slog.Group("provider", "client_secret", "s3cr3t", "name", "copilot"))

	var rec map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatalf("invalid JSON log: %v: %s", err, buf.String())
	}
	if rec["apiKey"] != Redacted || rec["Authorization"] != Redacted {
		t.Fatalf("secrets leaked: %s", buf.String())
	}
	group, _ := rec["provider"].(map[string]any)
	if group["client_secret"] != Redacted || group["name"] != "copilot" {
		t.Fatalf("group not redacted correctly: %s", buf.String())
	}
	if rec["url"] != "https://litellm.local" {
		t.Fatalf("non-sensitive value altered: %s", buf.String())
	}
}

func TestNewLoggerLevelFiltering(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	log := NewLogger(LogOptions{Writer: &buf, Level: slog.LevelWarn})
	log.Info("hidden")
	log.Warn("shown")
	if strings.Contains(buf.String(), "hidden") || !strings.Contains(buf.String(), "shown") {
		t.Fatalf("unexpected output: %q", buf.String())
	}
}

func TestParseLevel(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want slog.Level
	}{
		{"debug", slog.LevelDebug},
		{"INFO", slog.LevelInfo},
		{"  warn\t", slog.LevelWarn},
		{"error", slog.LevelError},
		{"debug-4", slog.LevelDebug - 4},
	}
	for _, c := range cases {
		got, err := ParseLevel(c.in)
		if err != nil || got != c.want {
			t.Errorf("ParseLevel(%q) = %v, %v; want %v", c.in, got, err, c.want)
		}
	}
	if _, err := ParseLevel("loud"); err == nil {
		t.Error("expected error for invalid level")
	}
}

func TestParseLogFormat(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]LogFormat{"": LogFormatText, "text": LogFormatText, "JSON": LogFormatJSON} {
		got, err := ParseLogFormat(in)
		if err != nil || got != want {
			t.Errorf("ParseLogFormat(%q) = %v, %v", in, got, err)
		}
	}
	if _, err := ParseLogFormat("xml"); err == nil {
		t.Error("expected error for xml")
	}
}
