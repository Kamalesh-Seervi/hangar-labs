package termui

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// ProgressEvent is one renderable update.
type ProgressEvent struct {
	At       time.Time
	Level    string // debug | info | warn | error
	Step     string
	Message  string
	Progress *float64
	// Final marks the last event; Failed marks a failed outcome.
	Final  bool
	Failed bool
}

// Progress renders events. On a terminal it keeps a live spinner/status line
// at the bottom and prints history above it; otherwise it prints one plain,
// timestamped line per event (friendly to CI logs).
type Progress struct {
	out     io.Writer
	style   Style
	tty     bool
	verbose bool

	mu      sync.Mutex
	status  string
	percent float64
	frame   int
	drawn   bool
	stop    chan struct{}
	done    chan struct{}
}

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// NewProgress returns a renderer. verbose shows debug events.
func NewProgress(out io.Writer, style Style, tty, verbose bool) *Progress {
	return &Progress{out: out, style: style, tty: tty, verbose: verbose}
}

// Start begins animating the status line (no-op without a terminal).
func (p *Progress) Start() {
	if !p.tty {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stop != nil {
		return
	}
	stop, done := make(chan struct{}), make(chan struct{})
	p.stop, p.done = stop, done
	go func() {
		defer close(done)
		t := time.NewTicker(100 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				p.mu.Lock()
				p.frame = (p.frame + 1) % len(spinnerFrames)
				p.drawLocked()
				p.mu.Unlock()
			}
		}
	}()
}

// Stop ends the animation and clears the status line.
func (p *Progress) Stop() {
	p.mu.Lock()
	stop, done := p.stop, p.done
	p.stop = nil
	p.mu.Unlock()
	if stop != nil {
		close(stop)
		<-done
	}
	p.mu.Lock()
	p.clearLocked()
	p.mu.Unlock()
}

// Event renders one update.
func (p *Progress) Event(e ProgressEvent) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e.Progress != nil {
		p.percent = min(max(*e.Progress, 0), 1)
	}
	if text := statusText(e); text != "" && !e.Final {
		p.status = text
	}
	if e.Level == "debug" && !p.verbose {
		p.drawLocked()
		return
	}
	if !p.tty {
		_, _ = fmt.Fprintln(p.out, p.plainLine(e))
		return
	}
	p.clearLocked()
	_, _ = fmt.Fprintln(p.out, p.ttyLine(e))
	if !e.Final {
		p.drawLocked()
	}
}

func statusText(e ProgressEvent) string {
	if e.Step == "" {
		return e.Message
	}
	return e.Step + ": " + e.Message
}

func (p *Progress) plainLine(e ProgressEvent) string {
	at := e.At
	if at.IsZero() {
		at = time.Now()
	}
	level := strings.ToUpper(e.Level)
	if level == "" {
		level = "INFO"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %-5s ", at.UTC().Format(time.RFC3339), level)
	if e.Progress != nil {
		fmt.Fprintf(&b, "[%3.0f%%] ", *e.Progress*100)
	}
	b.WriteString(statusText(e))
	return b.String()
}

func (p *Progress) ttyLine(e ProgressEvent) string {
	s := p.style
	icon := s.Dim("•")
	switch {
	case e.Final && e.Failed:
		icon = s.Red("✗")
	case e.Final:
		icon = s.Green("✓")
	case e.Level == "error":
		icon = s.Red("✗")
	case e.Level == "warn":
		icon = s.Yellow("!")
	case e.Level == "debug":
		icon = s.Dim("·")
	}
	msg := e.Message
	if e.Level == "error" || (e.Final && e.Failed) {
		msg = s.Red(msg)
	}
	if e.Step != "" {
		return fmt.Sprintf("%s %s %s", icon, s.Bold(e.Step), msg)
	}
	return icon + " " + msg
}

// drawLocked repaints the status line in place. Caller holds p.mu.
func (p *Progress) drawLocked() {
	if !p.tty || p.status == "" {
		return
	}
	line := fmt.Sprintf("%s %s %s", p.style.Cyan(spinnerFrames[p.frame]), p.style.Dim(fmt.Sprintf("[%3.0f%%]", p.percent*100)), p.status)
	_, _ = fmt.Fprint(p.out, "\r\x1b[2K"+line)
	p.drawn = true
}

// clearLocked erases the status line. Caller holds p.mu.
func (p *Progress) clearLocked() {
	if p.tty && p.drawn {
		_, _ = fmt.Fprint(p.out, "\r\x1b[2K")
		p.drawn = false
	}
}
