package kind

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"unicode"

	kindlog "sigs.k8s.io/kind/pkg/log"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/provider"
)

// logger adapts kind's logger: user-facing status lines become progress
// messages, everything else goes to the debug log.
type logger struct {
	log      *slog.Logger
	progress provider.Progress

	mu   sync.Mutex
	last string
}

func newLogger(log *slog.Logger, progress provider.Progress) *logger {
	return &logger{log: log, progress: progress}
}

func (l *logger) Warn(message string) { l.log.Warn("kind: " + cleanStatus(message)) }

func (l *logger) Warnf(format string, args ...any) { l.Warn(fmt.Sprintf(format, args...)) }

func (l *logger) Error(message string) { l.log.Error("kind: " + cleanStatus(message)) }

func (l *logger) Errorf(format string, args ...any) { l.Error(fmt.Sprintf(format, args...)) }

func (l *logger) V(level kindlog.Level) kindlog.InfoLogger { return infoLogger{l: l, level: level} }

func (l *logger) status(raw string) {
	trimmed := strings.TrimSpace(raw)
	// kind prints " • step  ..." when a step starts and " ✓ step" when it ends.
	if !strings.HasPrefix(trimmed, "•") {
		l.log.Debug("kind: " + cleanStatus(raw))
		return
	}
	msg := cleanStatus(raw)
	if msg == "" || l.progress == nil {
		return
	}
	l.mu.Lock()
	dup := msg == l.last
	l.last = msg
	l.mu.Unlock()
	if !dup {
		l.progress(msg)
	}
}

type infoLogger struct {
	l     *logger
	level kindlog.Level
}

func (i infoLogger) Info(message string) {
	if i.level == 0 {
		i.l.status(message)
		return
	}
	i.l.log.Debug("kind: " + strings.TrimSpace(message))
}

func (i infoLogger) Infof(format string, args ...any) { i.Info(fmt.Sprintf(format, args...)) }

func (i infoLogger) Enabled() bool { return true }

// cleanStatus strips kind's bullets, ellipses, ANSI colors and emoji:
// " • Ensuring node image (kindest/node:v1.37.0) 🖼  ...\n" -> "Ensuring node image (kindest/node:v1.37.0)".
func cleanStatus(s string) string {
	var b strings.Builder
	inEscape := false
	for _, r := range s {
		switch {
		case inEscape:
			if r == 'm' {
				inEscape = false
			}
		case r == '\x1b':
			inEscape = true
		case r == '•' || r == '✓' || r == '✗' || r == '\uFE0F' || unicode.Is(unicode.So, r) || unicode.Is(unicode.Sk, r):
		default:
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	out = strings.TrimSpace(strings.TrimSuffix(out, "..."))
	return strings.Join(strings.Fields(out), " ")
}
