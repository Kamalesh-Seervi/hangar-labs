package blueprint

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/yaml"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/fsutil"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/githost"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/pki"
)

// Defaults applied to omitted fields.
const (
	DefaultDomain  = "hangar.localhost"
	DefaultWorkers = 1
	maxNameLen     = 40 // node hostnames are "hangar-<name>-control-plane" (63 chars max)
	maxWorkers     = 10
)

// MaxBlueprintSize bounds blueprint files; anything larger is not a blueprint.
const MaxBlueprintSize = 1 << 20

var (
	nameRE    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	versionRE = regexp.MustCompile(`^v?[0-9]+\.[0-9]+(\.[0-9]+)?$`)
)

// New returns a blueprint with defaults for the given name and profiles. New
// kind labs get one worker so scheduling and node-failure drills are realistic.
func New(name string, profiles ...string) Lab {
	lab := Lab{APIVersion: APIVersion, Kind: KindLab, Metadata: Metadata{Name: name}}
	lab.Spec.Profiles = profiles
	lab.Spec.Nodes.Workers = DefaultWorkers
	lab.ApplyDefaults()
	return lab
}

// Parse decodes and validates a blueprint. Unknown and duplicate fields are errors.
func Parse(data []byte) (Lab, error) {
	if len(data) > MaxBlueprintSize {
		return Lab{}, errdefs.Newf(errdefs.KindInvalidArgument, "blueprint is larger than %d bytes", MaxBlueprintSize)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return Lab{}, errdefs.New(errdefs.KindInvalidArgument, "blueprint is empty")
	}
	var lab Lab
	if err := yaml.UnmarshalStrict(data, &lab); err != nil {
		return Lab{}, errdefs.Wrap(errdefs.KindInvalidArgument, err)
	}
	lab.ApplyDefaults()
	if err := lab.Validate(); err != nil {
		return Lab{}, err
	}
	return lab, nil
}

// Load reads and validates the blueprint at path.
func Load(path string) (Lab, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the user chooses which blueprint to load
	if errors.Is(err, fs.ErrNotExist) {
		return Lab{}, errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "blueprint %s not found", path),
			"create one with 'hangar init', or pass -f <file>")
	}
	if err != nil {
		return Lab{}, err
	}
	lab, err := Parse(data)
	if err != nil {
		return Lab{}, errdefs.WithHint(fmt.Errorf("%s: %w", path, err), "schema: "+SchemaURL)
	}
	return lab, nil
}

// Marshal renders the blueprint as YAML with an editor schema modeline.
func Marshal(lab Lab) ([]byte, error) {
	out, err := yaml.Marshal(lab)
	if err != nil {
		return nil, err
	}
	return append([]byte("# yaml-language-server: $schema="+SchemaURL+"\n"), out...), nil
}

// Write validates lab and writes it atomically to path. It refuses to replace
// an existing file unless overwrite is set.
func Write(path string, lab Lab, overwrite bool) error {
	if err := lab.Validate(); err != nil {
		return err
	}
	if !overwrite {
		if _, err := os.Stat(path); err == nil {
			return errdefs.WithHint(errdefs.Newf(errdefs.KindAlreadyExists, "%s already exists", path), "use --force to overwrite it")
		}
	}
	data, err := Marshal(lab)
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(path, data, 0o644) //nolint:gosec // blueprints are meant to be shared and committed
}

// ApplyDefaults fills omitted fields. It is idempotent. Omitted workers mean
// zero (a single-node cluster), so that `workers: 0` round-trips.
func (l *Lab) ApplyDefaults() {
	s := &l.Spec
	if s.Provider == "" {
		s.Provider = ProviderKind
	}
	if s.Nodes.ControlPlanes == 0 {
		s.Nodes.ControlPlanes = 1
	}
	if s.Domain == "" {
		s.Domain = DefaultDomain
	}
	s.Domain = strings.ToLower(strings.TrimSuffix(s.Domain, "."))
}

// Validate checks the blueprint structurally and reports every problem at once.
// Profile and module names are checked against the catalog by the module system.
func (l *Lab) Validate() error {
	var errs []error
	add := func(field, format string, args ...any) {
		errs = append(errs, fmt.Errorf("%s: %s", field, fmt.Sprintf(format, args...)))
	}

	if l.APIVersion != APIVersion {
		add("apiVersion", "must be %q, got %q", APIVersion, l.APIVersion)
	}
	if l.Kind != KindLab {
		add("kind", "must be %q, got %q", KindLab, l.Kind)
	}
	if n := l.Metadata.Name; n == "" {
		add("metadata.name", "required")
	} else if len(n) > maxNameLen || !nameRE.MatchString(n) {
		add("metadata.name", "%q must be lowercase letters, digits and dashes (at most %d characters)", n, maxNameLen)
	}

	s := l.Spec
	switch s.Provider {
	case ProviderKind, ProviderCRC:
	default:
		add("spec.provider", "%q must be kind or crc", s.Provider)
	}
	if s.KubernetesVersion != "" && !versionRE.MatchString(s.KubernetesVersion) {
		add("spec.kubernetesVersion", "%q must look like v1.35 or v1.35.2", s.KubernetesVersion)
	}
	if s.Nodes.ControlPlanes != 1 && s.Nodes.ControlPlanes != 3 {
		add("spec.nodes.controlPlanes", "must be 1 or 3, got %d", s.Nodes.ControlPlanes)
	}
	if s.Nodes.Workers < 0 || s.Nodes.Workers > maxWorkers {
		add("spec.nodes.workers", "must be between 0 and %d, got %d", maxWorkers, s.Nodes.Workers)
	}
	if s.Provider == ProviderCRC {
		if s.Nodes.ControlPlanes != 1 || s.Nodes.Workers != 0 {
			add("spec.nodes", "OpenShift Local (crc) is single-node: use controlPlanes: 1 and workers: 0")
		}
		if s.KubernetesVersion != "" {
			add("spec.kubernetesVersion", "not supported with crc (the OpenShift version is set by the crc release)")
		}
	}
	if msgs := validation.IsDNS1123Subdomain(s.Domain); len(msgs) > 0 {
		add("spec.domain", "%q is not a valid DNS name: %s", s.Domain, strings.Join(msgs, "; "))
	} else if !strings.Contains(s.Domain, ".") {
		add("spec.domain", "%q must have at least two labels (e.g. hangar.localhost)", s.Domain)
	} else if !pki.DomainPermitted(s.Domain) {
		add("spec.domain", "%q must be under one of %s: the lab CA only signs reserved development domains", s.Domain, strings.Join(pki.PermittedDomains, ", "))
	}
	for _, p := range []struct {
		field string
		port  int
	}{{"spec.ports.http", s.Ports.HTTP}, {"spec.ports.https", s.Ports.HTTPS}} {
		if p.port < 0 || p.port > 65535 {
			add(p.field, "must be between 0 and 65535, got %d", p.port)
		}
	}
	if s.Ports.HTTP != 0 && s.Ports.HTTP == s.Ports.HTTPS {
		add("spec.ports", "http and https must use different ports")
	}
	seen := map[string]bool{}
	for i, p := range s.Profiles {
		field := fmt.Sprintf("spec.profiles[%d]", i)
		switch {
		case !nameRE.MatchString(p):
			add(field, "%q is not a valid profile name", p)
		case seen[p]:
			add(field, "duplicate profile %q", p)
		}
		seen[p] = true
	}
	for _, name := range sortedKeys(s.Modules) {
		m := s.Modules[name]
		field := "spec.modules." + name
		if !nameRE.MatchString(name) {
			add(field, "%q is not a valid module name", name)
		}
		if m.Enabled != nil && !*m.Enabled && (m.Version != "" || len(m.Values) > 0) {
			add(field, "version and values have no effect on a disabled module")
		}
	}
	validateGit(s.Git, add)
	if s.Budget.CPUs < 0 {
		add("spec.budget.cpus", "must not be negative")
	}
	if s.Budget.Memory != "" {
		if q, err := resource.ParseQuantity(s.Budget.Memory); err != nil {
			add("spec.budget.memory", "%q is not a quantity such as 16Gi", s.Budget.Memory)
		} else if q.Sign() <= 0 {
			add("spec.budget.memory", "must be positive")
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return errdefs.Wrap(errdefs.KindInvalidArgument, fmt.Errorf("invalid blueprint:\n%w", errors.Join(errs...)))
}

// BudgetMemoryBytes returns the memory budget in bytes, or 0 when unset.
func (l *Lab) BudgetMemoryBytes() int64 {
	if l.Spec.Budget.Memory == "" {
		return 0
	}
	q, err := resource.ParseQuantity(l.Spec.Budget.Memory)
	if err != nil {
		return 0
	}
	return q.Value()
}

// maxGitRepos bounds spec.git.repos.
const maxGitRepos = 50

func validateGit(g Git, add func(field, format string, args ...any)) {
	switch g.Provider {
	case "", GitGitea:
		if g.URL != "" || len(g.Repos) > 0 {
			add("spec.git", "url and repos are only used with provider github")
		}
	case GitGitHub:
		if _, err := githost.NormalizeWeb(g.URL); err != nil {
			add("spec.git.url", "%v", err)
			return
		}
		if len(g.Repos) > maxGitRepos {
			add("spec.git.repos", "at most %d repositories, got %d", maxGitRepos, len(g.Repos))
		}
		seen := map[string]bool{}
		for i, ref := range g.Repos {
			field := fmt.Sprintf("spec.git.repos[%d]", i)
			r, err := githost.ParseRepo(g.URL, ref)
			switch {
			case err != nil:
				add(field, "%v", err)
			case seen[strings.ToLower(r.FullName())]:
				add(field, "duplicate repository %s", r.FullName())
			}
			seen[strings.ToLower(r.FullName())] = true
		}
	default:
		add("spec.git.provider", "%q must be gitea or github", g.Provider)
	}
}

// ModuleEnabled reports an explicit enable/disable override for a module.
func (l *Lab) ModuleEnabled(name string) (enabled, set bool) {
	m, ok := l.Spec.Modules[name]
	if !ok || m.Enabled == nil {
		return false, false
	}
	return *m.Enabled, true
}

// ClusterName is the provider-level cluster name; the prefix keeps hangar labs
// apart from other kind clusters on the machine.
func (l *Lab) ClusterName() string { return "hangar-" + l.Metadata.Name }

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
