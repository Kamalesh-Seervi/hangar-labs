// Package iac scaffolds OpenTofu and Terraform projects that manage a
// hangar lab: the kubernetes and helm providers configured for the lab's
// kubeconfig, state stored in the lab, and a working example.
package iac

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"text/template"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/fsutil"
)

//go:embed scaffold/*.tmpl
var files embed.FS

// Project describes the project to generate.
type Project struct {
	// Name names the state Secret and the example's namespace.
	Name           string
	Lab            string
	Domain         string
	HTTPSPort      int
	Kubeconfig     string
	StateNamespace string
	// Tool is "tofu" or "terraform".
	Tool string
}

// Tools in order of preference.
var Tools = []string{"tofu", "terraform"}

// DetectTool returns the first installed tool, or "" if none is.
func DetectTool(lookPath func(string) (string, error)) string {
	for _, t := range Tools {
		if _, err := lookPath(t); err == nil {
			return t
		}
	}
	return ""
}

// targets maps templates to file names.
var targets = map[string]string{
	"versions.tf.tmpl":  "versions.tf",
	"providers.tf.tmpl": "providers.tf",
	"variables.tf.tmpl": "variables.tf",
	"main.tf.tmpl":      "main.tf",
	"gitignore.tmpl":    ".gitignore",
	"README.md.tmpl":    "README.md",
}

// normalize applies defaults and validates p. Everything lands in HCL or
// Kubernetes names, so it is checked up front rather than left to fail at
// init or apply time.
func (p *Project) normalize() error {
	if p.Tool == "" {
		p.Tool = Tools[0]
	}
	if p.StateNamespace == "" {
		p.StateNamespace = "default"
	}
	var errs []error
	invalid := func(format string, args ...any) {
		errs = append(errs, errdefs.Newf(errdefs.KindInvalidArgument, format, args...))
	}
	if msgs := validation.IsDNS1123Label(p.Name); len(msgs) > 0 {
		invalid("project name %q: %s (it names a namespace and the state Secret)", p.Name, strings.Join(msgs, "; "))
	}
	if msgs := validation.IsDNS1123Label(p.StateNamespace); len(msgs) > 0 {
		invalid("state namespace %q: %s", p.StateNamespace, strings.Join(msgs, "; "))
	}
	if p.Lab == "" {
		invalid("lab name is empty")
	}
	if msgs := validation.IsDNS1123Subdomain(p.Domain); len(msgs) > 0 {
		invalid("lab domain %q: %s", p.Domain, strings.Join(msgs, "; "))
	}
	if p.HTTPSPort < 1 || p.HTTPSPort > 65535 {
		invalid("lab HTTPS port %d is out of range", p.HTTPSPort)
	}
	if !filepath.IsAbs(p.Kubeconfig) {
		invalid("lab kubeconfig %q is not an absolute path", p.Kubeconfig)
	}
	if !slices.Contains(Tools, p.Tool) {
		invalid("tool %q: want one of %s", p.Tool, strings.Join(Tools, ", "))
	}
	return errors.Join(errs...)
}

// funcs are the template functions available to scaffold templates.
var funcs = template.FuncMap{"hcl": hclString}

// hclString quotes s as an HCL string literal, escaping everything HCL would
// otherwise interpret: backslashes, quotes, control characters and the ${
// and %{ template introducers.
func hclString(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for i := range len(s) {
		switch c := s[i]; c {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '$', '%':
			b.WriteByte(c)
			if i+1 < len(s) && s[i+1] == '{' {
				b.WriteByte(c)
			}
		default:
			if c < 0x20 || c == 0x7f {
				_, _ = fmt.Fprintf(&b, `\u%04x`, c)
				continue
			}
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// Scaffold writes the project into dir and returns the files written. It
// refuses to overwrite files unless force is set.
func Scaffold(dir string, p Project, force bool) ([]string, error) {
	if err := p.normalize(); err != nil {
		return nil, err
	}
	rendered := make(map[string][]byte, len(targets))
	for tmplName, out := range targets {
		raw, err := files.ReadFile("scaffold/" + tmplName)
		if err != nil {
			return nil, err
		}
		t, err := template.New(tmplName).Option("missingkey=error").Funcs(funcs).Parse(string(raw))
		if err != nil {
			return nil, err
		}
		var buf bytes.Buffer
		if err := t.Execute(&buf, p); err != nil {
			return nil, fmt.Errorf("rendering %s: %w", out, err)
		}
		rendered[out] = buf.Bytes()
	}
	if !force {
		var existing []string
		for out := range rendered {
			if _, err := os.Stat(filepath.Join(dir, out)); err == nil {
				existing = append(existing, out)
			} else if !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
		}
		if len(existing) > 0 {
			slices.Sort(existing)
			return nil, errdefs.WithHint(errdefs.Newf(errdefs.KindAlreadyExists, "%s already has %s", dir, strings.Join(existing, ", ")),
				"choose another directory, or overwrite with --force")
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // a project directory the user asked for
		return nil, err
	}
	written := make([]string, 0, len(rendered))
	for _, out := range slices.Sorted(maps.Keys(rendered)) {
		if err := fsutil.WriteFileAtomic(filepath.Join(dir, out), rendered[out], 0o644); err != nil {
			return written, err
		}
		written = append(written, out)
	}
	return written, nil
}

// LookPath is exec.LookPath, for DetectTool.
func LookPath(name string) (string, error) { return exec.LookPath(name) }
