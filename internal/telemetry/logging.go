// Package telemetry configures hangar's logging, metrics and tracing.
package telemetry

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
)

// LogFormat selects the slog handler.
type LogFormat string

// Supported log formats.
const (
	LogFormatText LogFormat = "text"
	LogFormatJSON LogFormat = "json"
)

// LogOptions configures NewLogger.
type LogOptions struct {
	Level     slog.Leveler
	Format    LogFormat
	Writer    io.Writer
	AddSource bool
}

// Redacted replaces values of attributes whose keys look sensitive.
const Redacted = "[REDACTED]"

var sensitiveKeyParts = []string{
	"password", "passwd", "secret", "token", "apikey", "api_key", "authorization",
	"credential", "private_key", "privatekey", "cookie", "session",
}

// IsSensitiveKey reports whether a log attribute key likely holds a secret.
func IsSensitiveKey(key string) bool {
	k := strings.ToLower(key)
	for _, part := range sensitiveKeyParts {
		if strings.Contains(k, part) {
			return true
		}
	}
	return false
}

// NewLogger builds a slog.Logger. Attributes with sensitive-looking keys are
// redacted as a last line of defense; callers must still avoid logging secrets.
func NewLogger(o LogOptions) *slog.Logger {
	w := o.Writer
	if w == nil {
		w = os.Stderr
	}
	level := o.Level
	if level == nil {
		level = slog.LevelInfo
	}
	ho := &slog.HandlerOptions{
		Level:     level,
		AddSource: o.AddSource,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Value.Kind() != slog.KindGroup && IsSensitiveKey(a.Key) {
				return slog.String(a.Key, Redacted)
			}
			return a
		},
	}
	var h slog.Handler
	if o.Format == LogFormatJSON {
		h = slog.NewJSONHandler(w, ho)
	} else {
		h = slog.NewTextHandler(w, ho)
	}
	return slog.New(h)
}

// ParseLevel parses debug|info|warn|error (case-insensitive), optionally with
// an offset such as "debug-4" for more verbose tracing.
func ParseLevel(s string) (slog.Level, error) {
	var l slog.Level
	if err := l.UnmarshalText([]byte(strings.TrimSpace(s))); err != nil {
		return slog.LevelInfo, fmt.Errorf("invalid log level %q (want debug, info, warn or error)", s)
	}
	return l, nil
}

// ParseLogFormat parses text|json.
func ParseLogFormat(s string) (LogFormat, error) {
	switch f := LogFormat(strings.ToLower(strings.TrimSpace(s))); f {
	case LogFormatText, LogFormatJSON:
		return f, nil
	case "":
		return LogFormatText, nil
	default:
		return LogFormatText, fmt.Errorf("invalid log format %q (want text or json)", s)
	}
}

// Discard returns a logger that drops everything; useful in tests.
func Discard() *slog.Logger { return slog.New(slog.DiscardHandler) }
