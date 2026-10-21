// Package termui renders hangar's terminal output: colors that respect
// NO_COLOR, table/JSON/YAML printing, and a TTY-aware progress view.
package termui

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"golang.org/x/term"
	"sigs.k8s.io/yaml"
)

// Format is an output format selected with -o.
type Format string

// Output formats.
const (
	FormatTable Format = "table"
	FormatJSON  Format = "json"
	FormatYAML  Format = "yaml"
)

// ParseFormat validates an -o value.
func ParseFormat(s string) (Format, error) {
	switch f := Format(strings.ToLower(strings.TrimSpace(s))); f {
	case "", FormatTable:
		return FormatTable, nil
	case FormatJSON, FormatYAML:
		return f, nil
	default:
		return FormatTable, fmt.Errorf("invalid output format %q (want table, json or yaml)", s)
	}
}

// IsTerminal reports whether w is an interactive terminal.
func IsTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd())) //nolint:gosec // fd fits in int on supported platforms
}

// ColorEnabled decides whether to emit ANSI colors, honoring --no-color,
// NO_COLOR (https://no-color.org), TERM=dumb and FORCE_COLOR.
func ColorEnabled(w io.Writer, noColorFlag bool, getenv func(string) string) bool {
	switch {
	case noColorFlag, getenv("NO_COLOR") != "", getenv("TERM") == "dumb":
		return false
	case getenv("FORCE_COLOR") != "":
		return true
	default:
		return IsTerminal(w)
	}
}

// Style applies ANSI styles when enabled.
type Style struct{ enabled bool }

// NewStyle returns a Style; when enabled is false every method is the identity.
func NewStyle(enabled bool) Style { return Style{enabled: enabled} }

// Enabled reports whether colors are emitted.
func (s Style) Enabled() bool { return s.enabled }

func (s Style) wrap(code, str string) string {
	if !s.enabled || str == "" {
		return str
	}
	return "\x1b[" + code + "m" + str + "\x1b[0m"
}

// Bold renders str in bold.
func (s Style) Bold(str string) string { return s.wrap("1", str) }

// Dim renders str dimmed.
func (s Style) Dim(str string) string { return s.wrap("2", str) }

// Red renders str in red.
func (s Style) Red(str string) string { return s.wrap("31", str) }

// Green renders str in green.
func (s Style) Green(str string) string { return s.wrap("32", str) }

// Yellow renders str in yellow.
func (s Style) Yellow(str string) string { return s.wrap("33", str) }

// Cyan renders str in cyan.
func (s Style) Cyan(str string) string { return s.wrap("36", str) }

// Printer writes command results in the selected format.
type Printer struct {
	Out    io.Writer
	Format Format
	Style  Style
}

// Print writes v as JSON or YAML, or calls table for the human format. table
// receives a tabwriter: separate columns with '\t'.
func (p *Printer) Print(v any, table func(w io.Writer) error) error {
	switch p.Format {
	case FormatJSON:
		enc := json.NewEncoder(p.Out)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	case FormatYAML:
		b, err := yaml.Marshal(v)
		if err != nil {
			return err
		}
		_, err = p.Out.Write(b)
		return err
	default:
		tw := tabwriter.NewWriter(p.Out, 0, 4, 2, ' ', 0)
		if err := table(tw); err != nil {
			return err
		}
		return tw.Flush()
	}
}
