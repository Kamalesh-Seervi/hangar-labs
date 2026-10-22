package module

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

// Selection is the resolved, ordered set of modules for a lab.
type Selection struct {
	// Modules are in dependency order.
	Modules []*Module
	// Levels group modules that can be installed concurrently; every module's
	// dependencies are in earlier levels.
	Levels [][]*Module
	// Reasons explains why each module is included.
	Reasons map[string]string
	// Skipped explains why modules of the selected profiles are left out.
	Skipped map[string]string
	// Warnings are non-fatal problems (e.g. overrides for unselected modules).
	Warnings []string
}

// Names returns the selected module names in dependency order.
func (s *Selection) Names() []string {
	out := make([]string, 0, len(s.Modules))
	for _, m := range s.Modules {
		out = append(out, m.Name())
	}
	return out
}

// Has reports whether a module is selected.
func (s *Selection) Has(name string) bool {
	_, ok := s.Reasons[name]
	return ok
}

// Requests sums the modules' resource estimates.
func (s *Selection) Requests() (cpuMillis, memoryBytes int64) {
	for _, m := range s.Modules {
		cpuMillis += m.CPUMillis()
		memoryBytes += m.MemoryBytes()
	}
	return cpuMillis, memoryBytes
}

// Resolve selects the modules a lab needs: the base profile, the lab's
// profiles, explicitly enabled modules and all transitive dependencies, minus
// explicitly disabled modules.
func (c *Catalog) Resolve(lab *blueprint.Lab) (*Selection, error) {
	reasons := map[string]string{}
	add := func(name, reason string) {
		if _, ok := reasons[name]; !ok {
			reasons[name] = reason
		}
	}
	base, err := c.Profile(BaseProfile)
	if err != nil {
		return nil, err
	}
	for _, name := range base.Spec.Modules {
		add(name, "base platform")
	}
	for _, pname := range lab.Spec.Profiles {
		p, err := c.Profile(pname)
		if err != nil {
			return nil, err
		}
		for _, name := range p.Spec.Modules {
			add(name, "profile "+pname)
		}
	}

	disabled := map[string]bool{}
	skipped := map[string]string{}
	var warnings []string
	// GitHub hosts the repositories of a lab that asks for it, so the
	// in-lab Git server is left out unless the blueprint enables it.
	if lab.Spec.Git.GitHub() {
		if _, inProfiles := reasons[GitServerModule]; inProfiles {
			if enabled, set := lab.ModuleEnabled(GitServerModule); !set || !enabled {
				delete(reasons, GitServerModule)
				skipped[GitServerModule] = "repositories are on " + githostName(lab.Spec.Git.Web())
			}
		}
	}
	for _, name := range sortedKeys(lab.Spec.Modules) {
		if _, err := c.Module(name); err != nil {
			return nil, err
		}
		cfg := lab.Spec.Modules[name]
		switch {
		case cfg.Enabled == nil:
		case *cfg.Enabled:
			add(name, "enabled in blueprint")
		default:
			disabled[name] = true
			delete(reasons, name)
		}
	}

	// Pull in dependencies transitively.
	queue := make([]string, 0, len(reasons))
	for name := range reasons {
		queue = append(queue, name)
	}
	slices.Sort(queue)
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		m, err := c.Module(name)
		if err != nil {
			return nil, err
		}
		for _, dep := range m.Spec.DependsOn {
			if disabled[dep] {
				return nil, errdefs.Newf(errdefs.KindInvalidArgument, "module %q requires %q, which is disabled in the blueprint", name, dep)
			}
			if _, ok := reasons[dep]; !ok {
				reasons[dep] = "required by " + name
				queue = append(queue, dep)
			}
		}
	}

	names := make([]string, 0, len(reasons))
	for name := range reasons {
		names = append(names, name)
	}
	slices.Sort(names)
	var unsupported []string
	for _, name := range names {
		if m := c.modules[name]; !m.Supports(lab.Spec.Provider) {
			unsupported = append(unsupported, name)
		}
	}
	if len(unsupported) > 0 {
		return nil, errdefs.Newf(errdefs.KindInvalidArgument, "modules not available on provider %s: %s", lab.Spec.Provider, strings.Join(unsupported, ", "))
	}
	for _, name := range sortedKeys(lab.Spec.Modules) {
		cfg := lab.Spec.Modules[name]
		if _, selected := reasons[name]; !selected && !disabled[name] && (cfg.Version != "" || len(cfg.Values) > 0) {
			warnings = append(warnings, fmt.Sprintf("settings for module %q are ignored: it is not part of this lab", name))
		}
	}
	if g := lab.Spec.Git; g.GitHub() && len(g.Repos) > 0 {
		if _, ok := reasons[GitOpsModule]; !ok {
			warnings = append(warnings, "spec.git.repos are not registered anywhere: Argo CD is not part of this lab (add the gitops profile)")
		}
	}

	levels, err := c.order(names)
	if err != nil {
		return nil, err
	}
	sel := &Selection{Levels: levels, Reasons: reasons, Skipped: skipped, Warnings: warnings}
	for _, level := range levels {
		sel.Modules = append(sel.Modules, level...)
	}
	return sel, nil
}

// Modules the Git source of a lab decides about.
const (
	// GitServerModule is the in-lab Git server, left out of GitHub labs.
	GitServerModule = "gitea"
	// GitOpsModule syncs repositories into the lab; GitHub repositories are
	// registered with it.
	GitOpsModule = "argocd"
)

func githostName(web string) string {
	return strings.TrimPrefix(strings.TrimPrefix(web, "https://"), "http://")
}

// order sorts modules into dependency levels and detects cycles.
func (c *Catalog) order(names []string) ([][]*Module, error) {
	level := map[string]int{}
	state := map[string]int{} // 0 unvisited, 1 visiting, 2 done
	var visit func(name string, stack []string) (int, error)
	visit = func(name string, stack []string) (int, error) {
		switch state[name] {
		case 1:
			cycle := append(slices.Clone(stack[slices.Index(stack, name):]), name)
			return 0, errdefs.Newf(errdefs.KindInvalidArgument, "dependency cycle: %s", strings.Join(cycle, " -> "))
		case 2:
			return level[name], nil
		}
		state[name] = 1
		lv := 0
		deps := slices.Clone(c.modules[name].Spec.DependsOn)
		slices.Sort(deps)
		for _, d := range deps {
			dl, err := visit(d, append(stack, name))
			if err != nil {
				return 0, err
			}
			lv = max(lv, dl+1)
		}
		state[name] = 2
		level[name] = lv
		return lv, nil
	}
	maxLevel := -1
	for _, n := range names {
		lv, err := visit(n, nil)
		if err != nil {
			return nil, err
		}
		maxLevel = max(maxLevel, lv)
	}
	levels := make([][]*Module, maxLevel+1)
	for _, n := range names {
		levels[level[n]] = append(levels[level[n]], c.modules[n])
	}
	return levels, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
