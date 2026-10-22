package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/lab"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/module"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/provider"
)

// ActionKind is a planned change.
type ActionKind string

// Planned changes.
const (
	ActionCreateCluster ActionKind = "create-cluster"
	ActionStartCluster  ActionKind = "start-cluster"
	ActionInstall       ActionKind = "install"
	ActionUpgrade       ActionKind = "upgrade"
	ActionRepair        ActionKind = "repair"
	ActionRemove        ActionKind = "remove"
	// ActionRegister gives Argo CD access to a GitHub repository.
	ActionRegister ActionKind = "register"
	// ActionUnregister removes a repository the blueprint no longer lists.
	ActionUnregister ActionKind = "unregister"
)

// Action is one planned change.
type Action struct {
	Kind   ActionKind `json:"kind"`
	Target string     `json:"target"`
	Reason string     `json:"reason,omitempty"`
}

// Plan is the set of changes `hangar up` will make.
type Plan struct {
	Lab       string   `json:"lab"`
	Provider  string   `json:"provider"`
	Exists    bool     `json:"exists"`
	Actions   []Action `json:"actions"`
	Unchanged []string `json:"unchanged,omitempty"`
	// Skipped are profile modules the blueprint leaves out, with why.
	Skipped     map[string]string `json:"skipped,omitempty"`
	Warnings    []string          `json:"warnings,omitempty"`
	CPUMillis   int64             `json:"cpuMillis"`
	MemoryBytes int64             `json:"memoryBytes"`
	HTTPPort    int               `json:"httpPort"`
	HTTPSPort   int               `json:"httpsPort"`

	selection *module.Selection
	hashes    map[string]string
	rc        module.RenderContext
	record    *lab.Record
	git       *gitPlan
}

// HasChanges reports whether applying the plan would change anything.
func (p *Plan) HasChanges() bool { return len(p.Actions) > 0 }

// PlanSummary counts a plan's changes, as in "2 to install, 0 to upgrade,
// 0 to repair, 0 to remove; 5 unchanged; 1 repository to register".
func PlanSummary(p *Plan) string {
	counts := map[ActionKind]int{}
	for _, a := range p.Actions {
		counts[a.Kind]++
	}
	s := fmt.Sprintf("%d to install, %d to upgrade, %d to repair, %d to remove; %d unchanged",
		counts[ActionInstall], counts[ActionUpgrade], counts[ActionRepair], counts[ActionRemove], len(p.Unchanged))
	if n := counts[ActionRegister]; n > 0 {
		s += fmt.Sprintf("; %d %s to register", n, repositories(n))
	}
	if n := counts[ActionUnregister]; n > 0 {
		s += fmt.Sprintf("; %d %s to unregister", n, repositories(n))
	}
	return s
}

// moduleAction returns the planned action for a module, if any.
func (p *Plan) moduleAction(name string) (Action, bool) {
	for _, a := range p.Actions {
		if a.Target == name && a.Kind != ActionCreateCluster && a.Kind != ActionStartCluster {
			return a, true
		}
	}
	return Action{}, false
}

// Plan computes the changes needed to make the lab match bp. It reads local
// state and the provider's view of the cluster; it never changes the cluster.
// It may create the local CA and the lab's secret seed.
func (e *Engine) Plan(ctx context.Context, bp *blueprint.Lab) (*Plan, error) {
	if err := bp.Validate(); err != nil {
		return nil, err
	}
	sel, err := e.d.Catalog.Resolve(bp)
	if err != nil {
		return nil, err
	}
	p := &Plan{Lab: bp.Metadata.Name, Provider: string(bp.Spec.Provider), selection: sel, Warnings: sel.Warnings, Skipped: sel.Skipped}
	p.CPUMillis, p.MemoryBytes = sel.Requests()

	rec, err := e.d.Store.Get(ctx, bp.Metadata.Name)
	switch {
	case errdefs.IsNotFound(err):
	case err != nil:
		return nil, err
	default:
		p.Exists, p.record = true, &rec
		if rec.Provider != string(bp.Spec.Provider) {
			return nil, errdefs.WithHint(errdefs.Newf(errdefs.KindFailedPrecondition,
				"lab %q runs on %s but the blueprint asks for %s", rec.Name, rec.Provider, bp.Spec.Provider),
				"changing the provider needs a new cluster: 'hangar destroy' first")
		}
		if n := rec.Spec.Spec.Nodes; n != bp.Spec.Nodes {
			p.Warnings = append(p.Warnings, fmt.Sprintf("node count changes (%d+%d -> %d+%d) apply only when the cluster is re-created",
				n.ControlPlanes, n.Workers, bp.Spec.Nodes.ControlPlanes, bp.Spec.Nodes.Workers))
		}
		if rec.Spec.Spec.Domain != bp.Spec.Domain {
			p.Warnings = append(p.Warnings, "changing spec.domain re-issues certificates and moves every endpoint")
		}
	}

	// Cluster. The provider is only consulted for existing labs, so planning a
	// new lab works even while the container engine is stopped.
	if !p.Exists {
		p.Actions = append(p.Actions, Action{Kind: ActionCreateCluster, Target: bp.ClusterName(), Reason: "new lab"})
		h, s, err := provider.ChoosePorts(bp.Spec.Ports.HTTP, bp.Spec.Ports.HTTPS, e.portFree())
		if err != nil {
			return nil, errdefs.WithHint(errdefs.Wrap(errdefs.KindFailedPrecondition, err), "set spec.ports in the blueprint")
		}
		p.HTTPPort, p.HTTPSPort = h, s
	} else {
		p.HTTPPort, p.HTTPSPort = p.record.HTTPPort, p.record.HTTPSPort
		if (bp.Spec.Ports.HTTP != 0 && bp.Spec.Ports.HTTP != p.HTTPPort) || (bp.Spec.Ports.HTTPS != 0 && bp.Spec.Ports.HTTPS != p.HTTPSPort) {
			p.Warnings = append(p.Warnings, "port changes apply only when the cluster is re-created")
		}
		var st provider.Status
		prov, err := e.d.Provider(bp.Spec.Provider)
		if err == nil {
			st, err = prov.Status(ctx, p.record.ClusterName)
		}
		switch {
		case err != nil:
			p.Warnings = append(p.Warnings, "cannot check the cluster: "+err.Error())
		case !st.Exists:
			p.Actions = append(p.Actions, Action{Kind: ActionCreateCluster, Target: p.record.ClusterName, Reason: "cluster is missing"})
		case !st.Running():
			p.Actions = append(p.Actions, Action{Kind: ActionStartCluster, Target: p.record.ClusterName, Reason: "cluster is stopped"})
		}
	}

	// Modules.
	rc, err := e.renderContext(bp, sel, p.HTTPPort, p.HTTPSPort)
	if err != nil {
		return nil, err
	}
	p.rc = rc
	p.hashes = map[string]string{}
	installed := map[string]lab.ModuleRecord{}
	if p.Exists {
		if installed, err = e.d.Store.Modules(ctx, p.Lab); err != nil {
			return nil, err
		}
	}
	clusterRebuilt := slices.ContainsFunc(p.Actions, func(a Action) bool { return a.Kind == ActionCreateCluster })
	for _, m := range sel.Modules {
		hash, err := e.moduleHash(m, rc, bp.Spec.Modules[m.Name()])
		if err != nil {
			return nil, err
		}
		p.hashes[m.Name()] = hash
		rec, ok := installed[m.Name()]
		switch {
		case !ok || clusterRebuilt:
			p.Actions = append(p.Actions, Action{Kind: ActionInstall, Target: m.Name(), Reason: sel.Reasons[m.Name()]})
		case rec.Status != lab.ModuleInstalled:
			p.Actions = append(p.Actions, Action{Kind: ActionRepair, Target: m.Name(), Reason: "previous attempt " + string(rec.Status)})
		case rec.ConfigHash != hash:
			reason := "configuration changed"
			if v := moduleVersion(e.d.Catalog, bp, m.Name()); v != "" && rec.Version != v {
				reason = fmt.Sprintf("version %s -> %s", rec.Version, v)
			}
			p.Actions = append(p.Actions, Action{Kind: ActionUpgrade, Target: m.Name(), Reason: reason})
		default:
			p.Unchanged = append(p.Unchanged, m.Name())
		}
	}
	if !clusterRebuilt {
		for _, name := range e.removalOrder(installed, sel) {
			p.Actions = append(p.Actions, Action{Kind: ActionRemove, Target: name, Reason: "no longer selected"})
		}
	}
	e.planGit(p, bp, installed, clusterRebuilt)
	return p, nil
}

// removalOrder lists installed modules that are no longer selected, dependents first.
func (e *Engine) removalOrder(installed map[string]lab.ModuleRecord, sel *module.Selection) []string {
	var gone []string
	for name := range installed {
		if !sel.Has(name) {
			gone = append(gone, name)
		}
	}
	slices.Sort(gone)
	depth := func(name string) int {
		m, err := e.d.Catalog.Module(name)
		if err != nil {
			return 0
		}
		d := 0
		for _, dep := range m.Spec.DependsOn {
			if slices.Contains(gone, dep) {
				d++
			}
		}
		return d
	}
	slices.SortStableFunc(gone, func(a, b string) int { return depth(b) - depth(a) })
	return gone
}

// moduleHash fingerprints everything that determines a module's installed state.
func (e *Engine) moduleHash(m *module.Module, rc module.RenderContext, cfg blueprint.ModuleConfig) (string, error) {
	type manifestFP struct {
		File, URL, SHA256, Phase, Rendered string
	}
	fp := struct {
		Name            string
		Namespace       string
		Helm            *module.HelmInstaller
		VersionOverride string
		Values          map[string]any
		Manifests       []manifestFP
		Endpoints       []module.Endpoint
	}{Name: m.Name(), Namespace: m.Spec.Namespace, Helm: m.Spec.Helm, VersionOverride: cfg.Version, Endpoints: m.Spec.Endpoints}
	if m.Spec.Helm != nil {
		vals, err := e.d.Catalog.Values(m, rc, cfg.Values)
		if err != nil {
			return "", err
		}
		fp.Values = vals
	}
	for _, s := range m.Spec.Manifests {
		f := manifestFP{File: s.File, URL: s.URL, SHA256: s.SHA256, Phase: s.Phase}
		if s.File != "" {
			out, err := e.d.Catalog.RenderManifestFile(m, s.File, rc)
			if err != nil {
				return "", err
			}
			sum := sha256.Sum256(out)
			f.Rendered = hex.EncodeToString(sum[:])
		}
		fp.Manifests = append(fp.Manifests, f)
	}
	b, err := json.Marshal(fp)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16]), nil
}
