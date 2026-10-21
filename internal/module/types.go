// Package module defines hangar's module catalog: the installable building
// blocks of a lab (Argo CD, Prometheus, ...) and the profiles that group them.
// Modules are data (YAML plus value/manifest templates), so the catalog can
// grow without Go changes.
package module

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/blueprint"
)

// API identifiers of catalog documents.
const (
	APIVersion  = "hangar/v1alpha1"
	KindModule  = "Module"
	KindProfile = "Profile"
)

// BaseProfile is always installed.
const BaseProfile = "base"

// DefaultTimeout bounds installing one module when the module sets none.
const DefaultTimeout = 10 * time.Minute

// Module is one installable component.
type Module struct {
	APIVersion string         `json:"apiVersion"`
	Kind       string         `json:"kind"`
	Metadata   ModuleMetadata `json:"metadata"`
	Spec       ModuleSpec     `json:"spec"`

	// Dir is the module's directory inside the catalog (set by the loader).
	Dir string `json:"-"`
}

// ModuleMetadata describes a module for humans.
type ModuleMetadata struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Category    string `json:"category"`
	// Equivalents maps platforms to the product this module stands in for,
	// e.g. {openshift: "OpenShift GitOps"}.
	Equivalents map[string]string `json:"equivalents,omitempty"`
	Docs        string            `json:"docs,omitempty"`
}

// ModuleSpec describes how to install a module.
type ModuleSpec struct {
	Namespace string   `json:"namespace"`
	DependsOn []string `json:"dependsOn,omitempty"`
	// Providers limits the module to some providers; empty means all.
	Providers []blueprint.Provider `json:"providers,omitempty"`
	Resources Resources            `json:"resources"`
	Helm      *HelmInstaller       `json:"helm,omitempty"`
	Manifests []ManifestSource     `json:"manifests,omitempty"`
	Health    Health               `json:"health,omitzero"`
	Endpoints []Endpoint           `json:"endpoints,omitempty"`
}

// Resources are the module's approximate steady-state requests.
type Resources struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
}

// HelmInstaller installs a chart.
type HelmInstaller struct {
	Repo    string `json:"repo,omitempty"`
	Chart   string `json:"chart"`
	Version string `json:"version"`
	// Values is a template file (relative to the module directory) rendered
	// with the lab context.
	Values string `json:"values,omitempty"`
	// ReleaseName defaults to the module name.
	ReleaseName string `json:"releaseName,omitempty"`
}

// ManifestSource is a set of Kubernetes manifests. Exactly one of File and URL is set.
type ManifestSource struct {
	// File is a template (relative to the module directory).
	File string `json:"file,omitempty"`
	// URL is a remote manifest, pinned by SHA256 of its content.
	URL    string `json:"url,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	// Phase is "pre" (applied before the Helm chart, e.g. Secrets the chart
	// references) or "post" (the default, after the chart is ready).
	Phase string `json:"phase,omitempty"`
}

// Manifest phases.
const (
	PhasePre  = "pre"
	PhasePost = "post"
)

// ManifestsFor returns the module's manifest sources for one phase.
func (m *Module) ManifestsFor(phase string) []ManifestSource {
	var out []ManifestSource
	for _, s := range m.Spec.Manifests {
		p := s.Phase
		if p == "" {
			p = PhasePost
		}
		if p == phase {
			out = append(out, s)
		}
	}
	return out
}

// Health configures readiness waiting.
type Health struct {
	Timeout Duration `json:"timeout,omitzero"`
}

// Endpoint is a web UI or API published through the lab gateway at
// https://<host>.<lab domain>.
type Endpoint struct {
	Name    string `json:"name"`
	Title   string `json:"title"`
	Host    string `json:"host"`
	Service string `json:"service"`
	Port    int    `json:"port"`
	// Path is appended to the URL shown to users (e.g. /grafana/login).
	Path        string       `json:"path,omitempty"`
	Credentials *Credentials `json:"credentials,omitempty"`
	// When names a boolean among the module's Helm values as a dotted path,
	// such as "alertmanager.enabled". The endpoint is published unless the
	// lab's blueprint sets that value to false, so turning off a chart's
	// component also removes its URL.
	When string `json:"when,omitempty"`
}

// Enabled reports whether the endpoint is published, given the values a
// blueprint sets for its module: only an explicit false at When hides it.
func (e *Endpoint) Enabled(values map[string]any) bool {
	if e.When == "" {
		return true
	}
	var v any = values
	for key := range strings.SplitSeq(e.When, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return true
		}
		if v, ok = m[key]; !ok {
			return true
		}
	}
	b, ok := v.(bool)
	return !ok || b
}

// Credentials tell users how to log in. Secrets are read on demand.
type Credentials struct {
	Username string `json:"username,omitempty"`
	// Secret holds the password (namespace defaults to the module's).
	Secret      string `json:"secret,omitempty"`
	Namespace   string `json:"namespace,omitempty"`
	PasswordKey string `json:"passwordKey,omitempty"`
	UsernameKey string `json:"usernameKey,omitempty"`
}

// Profile is a named set of modules.
type Profile struct {
	APIVersion string          `json:"apiVersion"`
	Kind       string          `json:"kind"`
	Metadata   ProfileMetadata `json:"metadata"`
	Spec       ProfileSpec     `json:"spec"`
}

// ProfileMetadata describes a profile.
type ProfileMetadata struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

// ProfileSpec lists a profile's modules.
type ProfileSpec struct {
	Modules []string `json:"modules"`
}

// Duration is a time.Duration that (un)marshals as "10m".
type Duration time.Duration

// UnmarshalJSON implements json.Unmarshaler.
func (d *Duration) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q", s)
	}
	*d = Duration(v)
	return nil
}

// MarshalJSON implements json.Marshaler.
func (d Duration) MarshalJSON() ([]byte, error) {
	return []byte(`"` + time.Duration(d).String() + `"`), nil
}

// Name returns the module name.
func (m *Module) Name() string { return m.Metadata.Name }

// Timeout returns the install timeout.
func (m *Module) Timeout() time.Duration {
	if m.Spec.Health.Timeout > 0 {
		return time.Duration(m.Spec.Health.Timeout)
	}
	return DefaultTimeout
}

// ReleaseName returns the Helm release name.
func (m *Module) ReleaseName() string {
	if m.Spec.Helm != nil && m.Spec.Helm.ReleaseName != "" {
		return m.Spec.Helm.ReleaseName
	}
	return m.Metadata.Name
}

// Supports reports whether the module can run on a provider.
func (m *Module) Supports(p blueprint.Provider) bool {
	return len(m.Spec.Providers) == 0 || slices.Contains(m.Spec.Providers, p)
}

// Version returns the pinned version for display.
func (m *Module) Version() string {
	if m.Spec.Helm != nil {
		return m.Spec.Helm.Version
	}
	return ""
}

// CPUMillis and MemoryBytes return the parsed resource estimate.
func (m *Module) CPUMillis() int64 {
	q, err := resource.ParseQuantity(m.Spec.Resources.CPU)
	if err != nil {
		return 0
	}
	return q.MilliValue()
}

// MemoryBytes returns the memory estimate in bytes.
func (m *Module) MemoryBytes() int64 {
	q, err := resource.ParseQuantity(m.Spec.Resources.Memory)
	if err != nil {
		return 0
	}
	return q.Value()
}

var (
	nameRE   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	sha256RE = regexp.MustCompile(`^[a-f0-9]{64}$`)
	// valuePathRE matches dotted Helm value paths such as grafana.enabled.
	valuePathRE = regexp.MustCompile(`^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)*$`)
)

// Validate checks a module definition and reports every problem.
func (m *Module) Validate() error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	if m.APIVersion != APIVersion || m.Kind != KindModule {
		add("apiVersion/kind must be %s/%s", APIVersion, KindModule)
	}
	if !nameRE.MatchString(m.Metadata.Name) {
		add("metadata.name %q is invalid", m.Metadata.Name)
	}
	if m.Metadata.Title == "" || m.Metadata.Description == "" || m.Metadata.Category == "" {
		add("metadata.title, description and category are required")
	}
	if !nameRE.MatchString(m.Spec.Namespace) {
		add("spec.namespace %q is invalid", m.Spec.Namespace)
	}
	for _, d := range m.Spec.DependsOn {
		if d == m.Metadata.Name {
			add("spec.dependsOn: module depends on itself")
		}
	}
	if _, err := resource.ParseQuantity(m.Spec.Resources.CPU); err != nil {
		add("spec.resources.cpu %q is not a quantity", m.Spec.Resources.CPU)
	}
	if _, err := resource.ParseQuantity(m.Spec.Resources.Memory); err != nil {
		add("spec.resources.memory %q is not a quantity", m.Spec.Resources.Memory)
	}
	if m.Spec.Helm == nil && len(m.Spec.Manifests) == 0 {
		add("spec must define helm or manifests")
	}
	if h := m.Spec.Helm; h != nil {
		if h.Chart == "" || h.Version == "" {
			add("spec.helm.chart and spec.helm.version are required (versions are always pinned)")
		}
		if h.Repo != "" {
			if u, err := url.Parse(h.Repo); err != nil || u.Scheme != "https" {
				add("spec.helm.repo %q must be an https URL", h.Repo)
			}
		} else if !strings.HasPrefix(h.Chart, "oci://") {
			add("spec.helm.chart must be an oci:// reference when no repo is set")
		}
	}
	for i, s := range m.Spec.Manifests {
		switch {
		case (s.File == "") == (s.URL == ""):
			add("spec.manifests[%d]: set exactly one of file and url", i)
		case s.URL != "" && !strings.HasPrefix(s.URL, "https://"):
			add("spec.manifests[%d].url must use https", i)
		case s.URL != "" && !sha256RE.MatchString(s.SHA256):
			add("spec.manifests[%d].sha256 must pin the remote manifest (64 hex characters)", i)
		case s.Phase != "" && s.Phase != PhasePre && s.Phase != PhasePost:
			add("spec.manifests[%d].phase must be pre or post", i)
		case s.Phase == PhasePre && m.Spec.Helm == nil:
			add("spec.manifests[%d]: phase pre only makes sense with a helm installer", i)
		}
	}
	seen := map[string]bool{}
	for i, e := range m.Spec.Endpoints {
		switch {
		case !nameRE.MatchString(e.Name) || seen[e.Name]:
			add("spec.endpoints[%d].name %q is invalid or duplicated", i, e.Name)
		case !nameRE.MatchString(e.Host):
			add("spec.endpoints[%d].host %q must be a single DNS label", i, e.Host)
		case e.Service == "" || e.Port <= 0 || e.Port > 65535:
			add("spec.endpoints[%d] needs a service and a valid port", i)
		case e.Path != "" && !strings.HasPrefix(e.Path, "/"):
			add("spec.endpoints[%d].path must start with /", i)
		case e.When != "" && !valuePathRE.MatchString(e.When):
			add("spec.endpoints[%d].when %q must be a dotted path of value keys, such as grafana.enabled", i, e.When)
		case e.When != "" && m.Spec.Helm == nil:
			add("spec.endpoints[%d].when reads Helm values, but the module has no helm installer", i)
		}
		seen[e.Name] = true
	}
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("module %q: %w", m.Metadata.Name, errors.Join(errs...))
}

// Validate checks a profile definition.
func (p *Profile) Validate() error {
	var errs []error
	if p.APIVersion != APIVersion || p.Kind != KindProfile {
		errs = append(errs, fmt.Errorf("apiVersion/kind must be %s/%s", APIVersion, KindProfile))
	}
	if !nameRE.MatchString(p.Metadata.Name) {
		errs = append(errs, fmt.Errorf("metadata.name %q is invalid", p.Metadata.Name))
	}
	if p.Metadata.Title == "" || p.Metadata.Description == "" {
		errs = append(errs, errors.New("metadata.title and description are required"))
	}
	if len(p.Spec.Modules) == 0 {
		errs = append(errs, errors.New("spec.modules must not be empty"))
	}
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("profile %q: %w", p.Metadata.Name, errors.Join(errs...))
}
