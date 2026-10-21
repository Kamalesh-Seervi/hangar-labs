package views

import (
	"context"
	"html"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/a-h/templ"
)

var (
	yamlKey     = regexp.MustCompile(`^(\s*-?\s*)("[^"]*"|'[^']*'|[^\s#"'][^:#]*?)(:)(\s|$)(.*)$`)
	yamlComment = regexp.MustCompile(`^(.*?)(\s+#.*)$`)
	yamlNumber  = regexp.MustCompile(`^-?\d+(\.\d+)?([eE][-+]?\d+)?$`)
	yamlBool    = regexp.MustCompile(`(?i)^(true|false|yes|no|on|off|null|~)$`)
)

// HighlightYAML renders YAML (or JSON) with syntax classes. Everything is
// escaped; only <span class> markup is added.
func HighlightYAML(src string) templ.Component {
	return templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
		var b strings.Builder
		for i, line := range strings.Split(src, "\n") {
			if i > 0 {
				b.WriteByte('\n')
			}
			highlightYAMLLine(&b, line)
		}
		_, err := io.WriteString(w, b.String())
		return err
	})
}

func highlightYAMLLine(b *strings.Builder, line string) {
	trim := strings.TrimLeft(line, " \t")
	if strings.HasPrefix(trim, "#") || strings.HasPrefix(trim, "//") {
		b.WriteString(html.EscapeString(line[:len(line)-len(trim)]))
		span(b, "y-com", trim)
		return
	}
	var rest string
	if m := yamlKey.FindStringSubmatch(line); m != nil {
		b.WriteString(html.EscapeString(m[1]))
		span(b, "y-key", m[2])
		span(b, "y-punct", m[3])
		b.WriteString(html.EscapeString(m[4]))
		rest = m[5]
	} else {
		lead := line[:len(line)-len(trim)]
		b.WriteString(html.EscapeString(lead))
		rest = trim
	}
	value, comment := rest, ""
	if m := yamlComment.FindStringSubmatch(rest); len(m) == 3 && !strings.ContainsAny(m[1], `"'`) {
		value, comment = m[1], m[2]
	}
	v := strings.TrimRight(strings.TrimSpace(value), ",")
	switch {
	case yamlBool.MatchString(v):
		span(b, "y-bool", value)
	case yamlNumber.MatchString(v):
		span(b, "y-num", value)
	case strings.HasPrefix(v, `"`) || strings.HasPrefix(v, `'`):
		span(b, "y-str", value)
	default:
		b.WriteString(html.EscapeString(value))
	}
	if comment != "" {
		span(b, "y-com", comment)
	}
}

func span(b *strings.Builder, class, text string) {
	if text == "" {
		return
	}
	b.WriteString(`<span class="`)
	b.WriteString(class)
	b.WriteString(`">`)
	b.WriteString(html.EscapeString(text))
	b.WriteString(`</span>`)
}

// DiffLines renders a unified diff with added and removed lines colored.
func DiffLines(diff string) templ.Component {
	return templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
		var b strings.Builder
		for _, line := range strings.Split(strings.TrimRight(diff, "\n"), "\n") {
			class := "ctx"
			switch {
			case strings.HasPrefix(line, "+++"), strings.HasPrefix(line, "---"), strings.HasPrefix(line, "@@"):
				class = "hunk"
			case strings.HasPrefix(line, "+"):
				class = "add"
			case strings.HasPrefix(line, "-"):
				class = "del"
			}
			span(&b, class, line+"\n")
		}
		_, err := io.WriteString(w, b.String())
		return err
	})
}

var sgrRE = regexp.MustCompile("\x1b\\[([0-9;]*)m")

// strip control sequences other than colors (cursor moves, line erases).
var csiRE = regexp.MustCompile("\x1b\\[[0-9;?]*[A-Za-ln-z]|\x1b\\][^\x07]*\x07|[\x00-\x08\x0b-\x1a\x1c-\x1f]")

var ansiColors = map[int]string{
	30: "ansi-gray", 31: "ansi-red", 32: "ansi-green", 33: "ansi-yellow", 34: "ansi-blue", 35: "ansi-magenta", 36: "ansi-cyan", 37: "ansi-white",
	90: "ansi-gray", 91: "ansi-red", 92: "ansi-green", 93: "ansi-yellow", 94: "ansi-blue", 95: "ansi-magenta", 96: "ansi-cyan", 97: "ansi-white",
}

// ANSI converts terminal output with SGR color codes into escaped HTML with
// color classes. Other escape sequences are dropped.
func ANSI(text string) string {
	text = csiRE.ReplaceAllString(text, "")
	var b strings.Builder
	open := false
	var color string
	var bold, dim bool
	flush := func() {
		if open {
			b.WriteString("</span>")
			open = false
		}
		cls := joinClass(color, map[bool]string{true: "ansi-bold"}[bold], map[bool]string{true: "ansi-dim"}[dim])
		if cls != "" {
			b.WriteString(`<span class="` + cls + `">`)
			open = true
		}
	}
	last := 0
	for _, m := range sgrRE.FindAllStringSubmatchIndex(text, -1) {
		b.WriteString(html.EscapeString(text[last:m[0]]))
		last = m[1]
		params := text[m[2]:m[3]]
		if params == "" {
			params = "0"
		}
		for _, p := range strings.Split(params, ";") {
			n, err := strconv.Atoi(p)
			if err != nil {
				continue
			}
			switch n {
			case 0:
				color, bold, dim = "", false, false
			case 1:
				bold = true
			case 2:
				dim = true
			case 22:
				bold, dim = false, false
			case 39:
				color = ""
			default:
				if c, ok := ansiColors[n]; ok {
					color = c
				}
			}
		}
		flush()
	}
	b.WriteString(html.EscapeString(text[last:]))
	if open {
		b.WriteString("</span>")
	}
	return b.String()
}

// Raw writes trusted, already-escaped HTML (from ANSI, Markdown or the
// highlighters).
func Raw(s string) templ.Component { return templ.Raw(s) }

func htmlEscape(s string) string { return html.EscapeString(s) }
