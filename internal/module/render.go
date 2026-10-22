package module

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"text/template"

	"sigs.k8s.io/yaml"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

// RenderContext is the data available to value and manifest templates.
type RenderContext struct {
	Lab       string
	Domain    string
	Provider  string
	Namespace string
	Ports     Ports
	// Modules lists the modules selected for the lab (for conditional config).
	Modules map[string]bool
	CA      CA
	// Seed derives stable per-lab secrets (see Password). It never appears in output.
	Seed []byte
}

// Password derives a stable secret for name from the lab seed, so re-rendering
// produces identical values (no spurious upgrades) without storing passwords.
func (rc RenderContext) Password(name string) (string, error) {
	if len(rc.Seed) < 16 {
		return "", errdefs.New(errdefs.KindFailedPrecondition, "lab secret seed is missing")
	}
	mac := hmac.New(sha256.New, rc.Seed)
	mac.Write([]byte("hangar/password/v1/" + name))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))[:24], nil
}

// Key derives a stable 256-bit key for name from the lab seed, base64-encoded
// for a Secret's data field (for example an OpenBao static seal key).
func (rc RenderContext) Key(name string) (string, error) {
	if len(rc.Seed) < 16 {
		return "", errdefs.New(errdefs.KindFailedPrecondition, "lab secret seed is missing")
	}
	mac := hmac.New(sha256.New, rc.Seed)
	mac.Write([]byte("hangar/key/v1/" + name))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil)), nil
}

// Ports are the lab gateway's host ports.
type Ports struct {
	HTTP  int
	HTTPS int
}

// CA is the lab's certificate authority, used to configure cert-manager.
type CA struct {
	CertPEM string
	KeyPEM  string
}

// Host returns the lab host name for a label: Host("argocd") = "argocd.hangar.localhost".
func (rc RenderContext) Host(label string) string { return label + "." + rc.Domain }

// URL returns the browser URL for a label, including the port when not 443.
func (rc RenderContext) URL(label string) string {
	u := "https://" + rc.Host(label)
	if rc.Ports.HTTPS != 0 && rc.Ports.HTTPS != 443 {
		u += ":" + strconv.Itoa(rc.Ports.HTTPS)
	}
	return u
}

func (rc RenderContext) funcs() template.FuncMap {
	return template.FuncMap{
		"host":     rc.Host,
		"url":      rc.URL,
		"password": rc.Password,
		"key":      rc.Key,
		"has":      func(name string) bool { return rc.Modules[name] },
		"b64enc":   func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) },
		"quote":    strconv.Quote,
		"indent": func(n int, s string) string {
			pad := strings.Repeat(" ", n)
			return pad + strings.ReplaceAll(s, "\n", "\n"+pad)
		},
		"toYaml": func(v any) (string, error) {
			b, err := yaml.Marshal(v)
			return strings.TrimSuffix(string(b), "\n"), err
		},
		"default": func(def, v any) any {
			if v == nil || v == "" {
				return def
			}
			return v
		},
		// list and dict build values for range, as in Helm's Sprig.
		"list": func(v ...any) []any { return v },
		"dict": func(kv ...any) (map[string]any, error) {
			if len(kv)%2 != 0 {
				return nil, errors.New("dict needs key-value pairs")
			}
			m := make(map[string]any, len(kv)/2)
			for i := 0; i < len(kv); i += 2 {
				k, ok := kv[i].(string)
				if !ok {
					return nil, fmt.Errorf("dict key %v is not a string", kv[i])
				}
				m[k] = kv[i+1]
			}
			return m, nil
		},
	}
}

// Render executes a template with the context. Unknown fields are errors.
func (rc RenderContext) Render(name string, text []byte) ([]byte, error) {
	t, err := template.New(name).Option("missingkey=error").Funcs(rc.funcs()).Parse(string(text))
	if err != nil {
		return nil, errdefs.Wrap(errdefs.KindInvalidArgument, fmt.Errorf("parsing template %s: %w", name, err))
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, rc); err != nil {
		return nil, errdefs.Wrap(errdefs.KindInvalidArgument, fmt.Errorf("rendering template %s: %w", name, err))
	}
	return buf.Bytes(), nil
}

// Values renders a module's Helm values and merges blueprint overrides on top.
func (c *Catalog) Values(m *Module, rc RenderContext, overrides map[string]any) (map[string]any, error) {
	base := map[string]any{}
	if m.Spec.Helm != nil && m.Spec.Helm.Values != "" {
		raw, err := c.ReadFile(m, m.Spec.Helm.Values)
		if err != nil {
			return nil, err
		}
		rc.Namespace = m.Spec.Namespace
		out, err := rc.Render(m.Name()+"/"+m.Spec.Helm.Values, raw)
		if err != nil {
			return nil, err
		}
		if err := yaml.Unmarshal(out, &base); err != nil {
			return nil, errdefs.Wrap(errdefs.KindInvalidArgument, fmt.Errorf("%s/%s: rendered values are not valid YAML: %w", m.Name(), m.Spec.Helm.Values, err))
		}
		if base == nil {
			base = map[string]any{}
		}
	}
	return DeepMerge(base, overrides), nil
}

// RenderManifestFile renders one of a module's manifest templates.
func (c *Catalog) RenderManifestFile(m *Module, rel string, rc RenderContext) ([]byte, error) {
	raw, err := c.ReadFile(m, rel)
	if err != nil {
		return nil, err
	}
	rc.Namespace = m.Spec.Namespace
	return rc.Render(m.Name()+"/"+rel, raw)
}

// DeepMerge returns base with overlay merged on top. Nested maps merge
// recursively; any other overlay value (including lists) replaces the base
// value, matching Helm's semantics. Inputs are not modified.
func DeepMerge(base, overlay map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(overlay))
	maps.Copy(out, base)
	for k, ov := range overlay {
		if om, ok := ov.(map[string]any); ok {
			if bm, ok := out[k].(map[string]any); ok {
				out[k] = DeepMerge(bm, om)
				continue
			}
			out[k] = DeepMerge(nil, om)
			continue
		}
		out[k] = ov
	}
	return out
}
