package termui

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestColorEnabled(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	if ColorEnabled(&buf, false, env(nil)) {
		t.Error("a buffer is not a terminal")
	}
	if !ColorEnabled(&buf, false, env(map[string]string{"FORCE_COLOR": "1"})) {
		t.Error("FORCE_COLOR must enable colors")
	}
	for _, e := range []map[string]string{{"NO_COLOR": "1", "FORCE_COLOR": "1"}, {"TERM": "dumb", "FORCE_COLOR": "1"}} {
		if ColorEnabled(&buf, false, env(e)) {
			t.Errorf("colors must be off for %v", e)
		}
	}
	if ColorEnabled(&buf, true, env(map[string]string{"FORCE_COLOR": "1"})) {
		t.Error("--no-color must win")
	}
}

func TestStyle(t *testing.T) {
	t.Parallel()
	if NewStyle(false).Red("x") != "x" {
		t.Error("disabled style must be identity")
	}
	if got := NewStyle(true).Green("ok"); got != "\x1b[32mok\x1b[0m" {
		t.Errorf("Green = %q", got)
	}
}

func TestParseFormat(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]Format{"": FormatTable, "table": FormatTable, "JSON": FormatJSON, "yaml": FormatYAML} {
		if got, err := ParseFormat(in); err != nil || got != want {
			t.Errorf("ParseFormat(%q) = %v, %v", in, got, err)
		}
	}
	if _, err := ParseFormat("xml"); err == nil {
		t.Error("xml must be rejected")
	}
}

func TestPrinterFormats(t *testing.T) {
	t.Parallel()
	v := struct {
		Name string `json:"name"`
		Size int    `json:"size"`
	}{"dev", 3}
	table := func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "NAME\tSIZE\n%s\t%d\n", v.Name, v.Size)
		return err
	}
	cases := map[Format]string{
		FormatJSON:  "{\n  \"name\": \"dev\",\n  \"size\": 3\n}\n",
		FormatYAML:  "name: dev\nsize: 3\n",
		FormatTable: "NAME  SIZE\ndev   3\n",
	}
	for f, want := range cases {
		var buf bytes.Buffer
		p := &Printer{Out: &buf, Format: f}
		if err := p.Print(v, table); err != nil {
			t.Fatal(err)
		}
		if buf.String() != want {
			t.Errorf("%s output = %q, want %q", f, buf.String(), want)
		}
	}
	p := &Printer{Out: io.Discard, Format: FormatTable}
	if err := p.Print(v, func(io.Writer) error { return errors.New("boom") }); err == nil {
		t.Error("table errors must propagate")
	}
}

func TestProgressPlain(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	p := NewProgress(&buf, NewStyle(false), false, false)
	p.Start()
	half := 0.5
	at := time.Date(2026, 10, 15, 10, 0, 0, 0, time.UTC)
	p.Event(ProgressEvent{At: at, Level: "info", Step: "cluster", Message: "creating"})
	p.Event(ProgressEvent{At: at, Level: "debug", Message: "hidden"})
	p.Event(ProgressEvent{At: at, Level: "warn", Step: "registry", Message: "port busy", Progress: &half})
	p.Event(ProgressEvent{At: at, Level: "info", Message: "succeeded", Final: true})
	p.Stop()
	want := "2026-10-15T10:00:00Z INFO  cluster: creating\n" +
		"2026-10-15T10:00:00Z WARN  [ 50%] registry: port busy\n" +
		"2026-10-15T10:00:00Z INFO  succeeded\n"
	if buf.String() != want {
		t.Fatalf("plain output:\n%q\nwant:\n%q", buf.String(), want)
	}
}

func TestProgressTTY(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	p := NewProgress(&buf, NewStyle(false), true, true)
	p.Start()
	p.Event(ProgressEvent{Level: "info", Step: "argocd", Message: "installing"})
	p.Event(ProgressEvent{Level: "error", Message: "boom", Final: true, Failed: true})
	p.Stop()
	out := buf.String()
	for _, want := range []string{"• argocd installing\n", "\r\x1b[2K", "argocd: installing", "✗ boom\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("tty output missing %q in %q", want, out)
		}
	}
	if !strings.HasSuffix(out, "✗ boom\n") && !strings.HasSuffix(out, "\r\x1b[2K") {
		t.Errorf("status line must be cleared at the end: %q", out)
	}
}
