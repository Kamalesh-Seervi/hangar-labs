package module

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

// Catalog is a validated set of modules and profiles.
type Catalog struct {
	fsys     fs.FS
	modules  map[string]*Module
	profiles map[string]*Profile
}

// Load reads and validates a catalog laid out as
//
//	modules/<name>/module.yaml   (plus the files it references)
//	profiles/<name>.yaml
func Load(fsys fs.FS) (*Catalog, error) {
	c := &Catalog{fsys: fsys, modules: map[string]*Module{}, profiles: map[string]*Profile{}}
	var errs []error

	moduleFiles, err := fs.Glob(fsys, "modules/*/module.yaml")
	if err != nil {
		return nil, err
	}
	for _, file := range moduleFiles {
		var m Module
		if err := readStrict(fsys, file, &m); err != nil {
			errs = append(errs, err)
			continue
		}
		m.Dir = path.Dir(file)
		if err := m.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", file, err))
			continue
		}
		if path.Base(m.Dir) != m.Metadata.Name {
			errs = append(errs, fmt.Errorf("%s: directory name must equal metadata.name %q", file, m.Metadata.Name))
			continue
		}
		if err := c.checkFiles(&m); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", file, err))
			continue
		}
		c.modules[m.Metadata.Name] = &m
	}

	profileFiles, err := fs.Glob(fsys, "profiles/*.yaml")
	if err != nil {
		return nil, err
	}
	for _, file := range profileFiles {
		var p Profile
		if err := readStrict(fsys, file, &p); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := p.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", file, err))
			continue
		}
		if strings.TrimSuffix(path.Base(file), ".yaml") != p.Metadata.Name {
			errs = append(errs, fmt.Errorf("%s: file name must equal metadata.name %q", file, p.Metadata.Name))
			continue
		}
		c.profiles[p.Metadata.Name] = &p
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("invalid catalog:\n%w", errors.Join(errs...))
	}
	if err := c.crossCheck(); err != nil {
		return nil, fmt.Errorf("invalid catalog:\n%w", err)
	}
	return c, nil
}

func readStrict(fsys fs.FS, file string, out any) error {
	data, err := fs.ReadFile(fsys, file)
	if err != nil {
		return err
	}
	if err := yaml.UnmarshalStrict(data, out); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	return nil
}

// checkFiles ensures referenced files exist and stay inside the module directory.
func (c *Catalog) checkFiles(m *Module) error {
	var refs []string
	if m.Spec.Helm != nil && m.Spec.Helm.Values != "" {
		refs = append(refs, m.Spec.Helm.Values)
	}
	for _, s := range m.Spec.Manifests {
		if s.File != "" {
			refs = append(refs, s.File)
		}
	}
	for _, rel := range refs {
		if !fs.ValidPath(rel) || strings.HasPrefix(rel, "../") {
			return fmt.Errorf("file reference %q must be a relative path inside the module directory", rel)
		}
		if _, err := fs.Stat(c.fsys, path.Join(m.Dir, rel)); err != nil {
			return fmt.Errorf("referenced file %q: %w", rel, err)
		}
	}
	return nil
}

func (c *Catalog) crossCheck() error {
	var errs []error
	if _, ok := c.profiles[BaseProfile]; !ok {
		errs = append(errs, fmt.Errorf("profile %q is required", BaseProfile))
	}
	for _, m := range c.Modules() {
		for _, d := range m.Spec.DependsOn {
			if _, ok := c.modules[d]; !ok {
				errs = append(errs, fmt.Errorf("module %q depends on unknown module %q", m.Name(), d))
			}
		}
	}
	for _, p := range c.Profiles() {
		for _, name := range p.Spec.Modules {
			if _, ok := c.modules[name]; !ok {
				errs = append(errs, fmt.Errorf("profile %q lists unknown module %q", p.Metadata.Name, name))
			}
		}
	}
	if len(errs) == 0 {
		names := make([]string, 0, len(c.modules))
		for n := range c.modules {
			names = append(names, n)
		}
		slices.Sort(names)
		if _, err := c.order(names); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Module returns a module by name.
func (c *Catalog) Module(name string) (*Module, error) {
	if m, ok := c.modules[name]; ok {
		return m, nil
	}
	return nil, notFound("module", name, c.moduleNames())
}

// Profile returns a profile by name.
func (c *Catalog) Profile(name string) (*Profile, error) {
	if p, ok := c.profiles[name]; ok {
		return p, nil
	}
	return nil, notFound("profile", name, c.profileNames())
}

// Modules returns all modules sorted by name.
func (c *Catalog) Modules() []*Module {
	out := make([]*Module, 0, len(c.modules))
	for _, n := range c.moduleNames() {
		out = append(out, c.modules[n])
	}
	return out
}

// Profiles returns all profiles, base first, then by name.
func (c *Catalog) Profiles() []*Profile {
	out := make([]*Profile, 0, len(c.profiles))
	for _, n := range c.profileNames() {
		out = append(out, c.profiles[n])
	}
	return out
}

// ProfilesOf lists the profiles that include a module.
func (c *Catalog) ProfilesOf(module string) []string {
	var out []string
	for _, p := range c.Profiles() {
		if slices.Contains(p.Spec.Modules, module) {
			out = append(out, p.Metadata.Name)
		}
	}
	return out
}

// ReadFile reads a file referenced by a module.
func (c *Catalog) ReadFile(m *Module, rel string) ([]byte, error) {
	if !fs.ValidPath(rel) {
		return nil, fmt.Errorf("invalid module file reference %q", rel)
	}
	return fs.ReadFile(c.fsys, path.Join(m.Dir, rel))
}

func (c *Catalog) moduleNames() []string {
	names := make([]string, 0, len(c.modules))
	for n := range c.modules {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

func (c *Catalog) profileNames() []string {
	names := make([]string, 0, len(c.profiles))
	for n := range c.profiles {
		names = append(names, n)
	}
	slices.SortFunc(names, func(a, b string) int {
		switch {
		case a == BaseProfile:
			return -1
		case b == BaseProfile:
			return 1
		default:
			return strings.Compare(a, b)
		}
	})
	return names
}

func notFound(kind, name string, known []string) error {
	err := errdefs.Newf(errdefs.KindNotFound, "unknown %s %q", kind, name)
	if s := suggest(name, known); s != "" {
		return errdefs.WithHint(err, fmt.Sprintf("did you mean %q?", s))
	}
	return errdefs.WithHint(err, "available: "+strings.Join(known, ", "))
}

// suggest returns the closest candidate within a small edit distance.
func suggest(name string, candidates []string) string {
	best, bestDist := "", len(name)/3+2
	for _, c := range candidates {
		if d := levenshtein(name, c); d < bestDist {
			best, bestDist = c, d
		}
	}
	return best
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}
