package views

import (
	"strings"
	"testing"
)

func TestMarkdownIsSafe(t *testing.T) {
	t.Parallel()
	out := Markdown("**bold** <script>alert(1)</script> <img src=x onerror=alert(1)> [x](javascript:alert(1))\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\n```yaml\nkey: <v>\n```")
	for _, bad := range []string{"<script", "<img", "javascript:", "onerror"} {
		if strings.Contains(out, bad) {
			t.Errorf("unsafe output contains %q:\n%s", bad, out)
		}
	}
	for _, want := range []string{"<strong>bold</strong>", "<table>", "<code class=\"language-yaml\">key: &lt;v&gt;"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestANSI(t *testing.T) {
	t.Parallel()
	got := ANSI("\x1b[32m✓\x1b[0m done <b>\x1b[1;31m!\x1b[0m\x1b[2K\x1b[1A")
	if strings.Contains(got, "<b>") || strings.Contains(got, "\x1b") {
		t.Fatalf("unsafe or unconverted: %q", got)
	}
	for _, want := range []string{`<span class="ansi-green">✓</span>`, "&lt;b&gt;", `<span class="ansi-red ansi-bold">!</span>`} {
		if !strings.Contains(got, want) {
			t.Errorf("%q lacks %q", got, want)
		}
	}
}

func FuzzANSI(f *testing.F) {
	f.Add("\x1b[31mred\x1b[0m <script>")
	f.Add("\x1b[1;2;38;5;196mx")
	f.Fuzz(func(t *testing.T, s string) {
		out := ANSI(s)
		if strings.Contains(out, "<script") || strings.Contains(out, "\x1b[") {
			t.Fatalf("ANSI(%q) = %q", s, out)
		}
		// Only our spans may produce tags.
		stripped := strings.NewReplacer("</span>", "").Replace(out)
		for i := strings.Index(stripped, "<"); i >= 0; i = strings.Index(stripped, "<") {
			if !strings.HasPrefix(stripped[i:], `<span class="`) {
				t.Fatalf("unexpected tag in %q", out)
			}
			stripped = stripped[i+1:]
		}
	})
}
