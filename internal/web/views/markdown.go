package views

import (
	"bytes"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer/html"
)

// md renders model output. Raw HTML in the source is escaped, not rendered
// (goldmark's default without html.WithUnsafe), and dangerous link schemes
// such as javascript: are dropped.
var md = goldmark.New(
	goldmark.WithExtensions(extension.Table, extension.Strikethrough, extension.Linkify, extension.TaskList),
	goldmark.WithRendererOptions(html.WithHardWraps()),
)

// Markdown renders Markdown to safe HTML.
func Markdown(src string) string {
	var buf bytes.Buffer
	if err := md.Convert([]byte(src), &buf); err != nil {
		return "<p>" + htmlEscape(src) + "</p>"
	}
	return buf.String()
}
