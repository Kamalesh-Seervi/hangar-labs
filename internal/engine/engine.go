package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/container"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/doctor"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/fsutil"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/helmx"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/kube"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/lab"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/module"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/pki"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/provider"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/retry"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/telemetry"
)

// Cluster is what the engine needs from a lab's Kubernetes cluster.
type Cluster interface {
	Ping(ctx context.Context) (string, error)
	Apply(ctx context.Context, objs []*unstructured.Unstructured, defaultNS string) error
	WaitReady(ctx context.Context, objs []*unstructured.Unstructured, defaultNS string, onProgress func([]kube.ObjectStatus)) error
	Delete(ctx context.Context, objs []*unstructured.Unstructured, defaultNS string) error
	SecretData(ctx context.Context, namespace, name string) (map[string][]byte, error)
	HelmApply(ctx context.Context, req helmx.Request) (helmx.Release, helmx.Outcome, error)
	HelmUninstall(ctx context.Context, name, namespace string, timeout time.Duration) error
	// ServerTime returns the API server's clock, or the local time when the
	// server cannot be reached.
	ServerTime(ctx context.Context) time.Time
}

// Registries start the image registries and return node mirror settings.
type Registries interface {
	Ensure(ctx context.Context) ([]provider.Mirror, error)
}

// Deps are the engine's collaborators.
type Deps struct {
	Store      *lab.Store
	Catalog    *module.Catalog
	Provider   func(blueprint.Provider) (provider.Provider, error)
	Registries Registries
	Connect    func(kubeconfig string) (Cluster, error)
	Fetcher    *module.Fetcher
	CA         func() (*pki.CA, error)
	// Capacity returns the container engine's details for resource checks.
	Capacity func(ctx context.Context) (container.Info, error)
	Paths    config.Paths
	PortFree provider.PortProbe
	// NoProxy lists cluster-internal hosts that must bypass an HTTP proxy.
	NoProxy []string
	// GitToken returns the access token for a GitHub host, or "" for
	// anonymous access; nil registers repositories without credentials.
	GitToken func(ctx context.Context, host string) (string, error)
	Log      *slog.Logger
	// Parallelism bounds concurrent module installs (default 4).
	Parallelism int
	// APITimeout bounds waiting for the API server after create/start (default 3m).
	APITimeout time.Duration
}

// Engine plans and applies labs.
type Engine struct{ d Deps }

// New returns an engine.
func New(d Deps) *Engine {
	if d.Log == nil {
		d.Log = telemetry.Discard()
	}
	if d.Parallelism <= 0 {
		d.Parallelism = 4
	}
	if d.APITimeout <= 0 {
		d.APITimeout = 3 * time.Minute
	}
	return &Engine{d: d}
}

func (e *Engine) portFree() provider.PortProbe {
	if e.d.PortFree != nil {
		return e.d.PortFree
	}
	return provider.LocalPortFree
}

func (e *Engine) files(name string) lab.Files { return lab.Files{Dir: e.d.Paths.LabDir(name)} }

// lock serializes operations on one lab across processes (CLI and daemon).
func (e *Engine) lock(ctx context.Context, name, op string) (*fsutil.FileLock, error) {
	path := filepath.Join(e.d.Paths.RunDir(), "lab-"+name+".lock")
	l, err := fsutil.TryLock(path, "hangar "+op+" "+name)
	if errdefs.IsConflict(err) {
		msg := "lab " + name + " is busy"
		if h := fsutil.Holder(path); h != "" {
			msg += " (" + h + ")" // "pid 7945: hangar up dev"
		}
		return nil, errdefs.WithHint(errdefs.New(errdefs.KindConflict, msg),
			"another hangar operation is changing this lab; wait for it to finish (see 'hangar jobs list')")
	}
	_ = ctx
	return l, err
}

func (e *Engine) renderContext(bp *blueprint.Lab, sel *module.Selection, httpPort, httpsPort int) (module.RenderContext, error) {
	ca, err := e.d.CA()
	if err != nil {
		return module.RenderContext{}, err
	}
	seed, err := e.files(bp.Metadata.Name).Seed()
	if err != nil {
		return module.RenderContext{}, fmt.Errorf("lab secret seed: %w", err)
	}
	mods := make(map[string]bool, len(sel.Modules))
	for _, n := range sel.Names() {
		mods[n] = true
	}
	return module.RenderContext{
		Lab: bp.Metadata.Name, Domain: bp.Spec.Domain, Provider: string(bp.Spec.Provider),
		Ports:   module.Ports{HTTP: httpPort, HTTPS: httpsPort},
		Modules: mods,
		CA:      module.CA{CertPEM: string(ca.CertPEM), KeyPEM: string(ca.KeyPEM)},
		Seed:    seed,
	}, nil
}

// UpOptions configures Up.
type UpOptions struct {
	// BlueprintPath is recorded for display.
	BlueprintPath string
	// Force skips the resource capacity check.
	Force bool
}

// Up makes the lab match the blueprint: it creates or starts the cluster,
// prepares registries and installs, upgrades or removes modules.
func (e *Engine) Up(ctx context.Context, bp *blueprint.Lab, o UpOptions, rep Reporter) (*Plan, error) {
	l, err := e.lock(ctx, bp.Metadata.Name, "up")
	if err != nil {
		return nil, err
	}
	defer func() { _ = l.Unlock() }()

	rep.Info("plan", "planning changes")
	plan, err := e.Plan(ctx, bp)
	if err != nil {
		return nil, err
	}
	for _, w := range plan.Warnings {
		rep.Warn("plan", w)
	}
	if err := e.checkCapacity(ctx, bp, plan, o.Force); err != nil {
		return plan, err
	}

	name := bp.Metadata.Name
	files := e.files(name)
	rec := lab.Record{
		Name: name, BlueprintPath: o.BlueprintPath, Spec: *bp, Provider: string(bp.Spec.Provider),
		ClusterName: bp.ClusterName(), Kubeconfig: files.Kubeconfig(),
		HTTPPort: plan.HTTPPort, HTTPSPort: plan.HTTPSPort, Status: lab.StatusCreating,
	}
	if plan.record != nil {
		rec.CreatedAt, rec.ClusterName, rec.Kubeconfig = plan.record.CreatedAt, plan.record.ClusterName, plan.record.Kubeconfig
	}
	if err := e.d.Store.Put(ctx, rec); err != nil {
		return plan, err
	}
	fail := func(err error) (*Plan, error) {
		_ = e.d.Store.SetStatus(context.WithoutCancel(ctx), name, lab.StatusFailed, err.Error())
		return plan, err
	}

	prov, err := e.d.Provider(bp.Spec.Provider)
	if err != nil {
		return fail(err)
	}
	totalSteps := float64(len(plan.selection.Modules) + 3)
	var stepsDone float64
	var stepMu sync.Mutex
	step := func(name, msg string) {
		stepMu.Lock()
		stepsDone++
		frac := stepsDone / totalSteps
		stepMu.Unlock()
		rep.Progress(frac, name, msg)
	}

	// 1. Cluster.
	for _, a := range plan.Actions {
		switch a.Kind {
		case ActionCreateCluster:
			rep.Infof("cluster", "creating %s cluster %s (HTTPS on 127.0.0.1:%d)", prov.Name(), rec.ClusterName, rec.HTTPSPort)
			err := prov.Create(ctx, provider.ClusterSpec{
				Name: rec.ClusterName, KubernetesVersion: bp.Spec.KubernetesVersion,
				ControlPlanes: bp.Spec.Nodes.ControlPlanes, Workers: bp.Spec.Nodes.Workers,
				HTTPPort: rec.HTTPPort, HTTPSPort: rec.HTTPSPort, Kubeconfig: rec.Kubeconfig,
				NoProxy: e.d.NoProxy,
			}, func(msg string) { rep.Info("cluster", msg) })
			if err != nil {
				return fail(err)
			}
			// A re-created cluster has none of the previously recorded modules.
			if err := e.forgetModules(ctx, name); err != nil {
				return fail(err)
			}
		case ActionStartCluster:
			rep.Info("cluster", "starting stopped cluster "+rec.ClusterName)
			if err := prov.Start(ctx, rec.ClusterName); err != nil {
				return fail(err)
			}
			if err := prov.ExportKubeconfig(ctx, rec.ClusterName, rec.Kubeconfig); err != nil {
				return fail(err)
			}
		default:
		}
	}
	step("cluster", "cluster is up")

	// 2. Registries and node pull settings (an optimization: failures are
	// warnings). Nodes are configured even without caches, for egress.
	var mirrors []provider.Mirror
	if e.d.Registries != nil {
		m, err := e.d.Registries.Ensure(ctx)
		if err != nil {
			rep.Warn("registry", "image cache unavailable, pulling directly: "+err.Error())
		}
		mirrors = m
	}
	if err := prov.ConfigureMirrors(ctx, rec.ClusterName, mirrors); err != nil {
		rep.Warn("registry", "could not configure image pulls on the nodes: "+err.Error())
	} else if len(mirrors) > 0 {
		rep.Info("registry", "image cache ready (local registry on localhost:5001)")
	}
	step("registry", "registries ready")

	// 3. API server.
	cl, err := e.connect(ctx, rec)
	if err != nil {
		return fail(err)
	}
	if err := e.waitAPI(ctx, cl, rep); err != nil {
		return fail(err)
	}
	e.warnClockSkew(ctx, cl, rep)
	step("cluster", "API server ready")

	// 4. Modules, in dependency order.
	failed, err := e.applyModules(ctx, cl, bp, plan, rep, step)
	if err != nil {
		return fail(err)
	}

	// 5. Removals.
	for _, a := range plan.Actions {
		if a.Kind != ActionRemove {
			continue
		}
		rep.Infof("module/"+a.Target, "removing %s", a.Target)
		if err := e.uninstallModule(ctx, cl, a.Target, plan.rc); err != nil {
			rep.Warn("module/"+a.Target, "removal failed: "+err.Error())
			failed = append(failed, a.Target)
			continue
		}
		if err := e.d.Store.DeleteModule(ctx, name, a.Target); err != nil {
			return fail(err)
		}
	}

	// 6. GitHub repositories for Argo CD.
	if plan.git != nil && !slices.Contains(failed, module.GitOpsModule) {
		if err := e.registerGitRepos(ctx, cl, plan.git, rep); err != nil {
			rep.Error("git", err.Error())
			failed = append(failed, "git repositories")
		}
	}

	if len(failed) > 0 {
		msg := "modules failed: " + strings.Join(failed, ", ")
		_ = e.d.Store.SetStatus(context.WithoutCancel(ctx), name, lab.StatusDegraded, msg)
		return plan, errdefs.WithHint(errdefs.New(errdefs.KindUnknown, msg),
			"see 'hangar jobs logs <id>' for details, then run 'hangar up' again to retry")
	}
	if err := e.d.Store.SetStatus(ctx, name, lab.StatusReady, ""); err != nil {
		return plan, err
	}
	return plan, nil
}

func (e *Engine) forgetModules(ctx context.Context, name string) error {
	mods, err := e.d.Store.Modules(ctx, name)
	if err != nil {
		return err
	}
	for m := range mods {
		if err := e.d.Store.DeleteModule(ctx, name, m); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) waitAPI(ctx context.Context, cl Cluster, rep Reporter) error {
	ctx, cancel := context.WithTimeout(ctx, e.d.APITimeout)
	defer cancel()
	var version string
	// A starting API server fails in many ways (refused connections, TLS
	// errors, 5xx with odd bodies): every error is retried until the timeout.
	anyError := func(error) bool { return true }
	err := retry.Do(ctx, retry.Policy{Initial: time.Second, Max: 5 * time.Second, Retryable: anyError}, func(ctx context.Context) error {
		v, err := cl.Ping(ctx)
		version = v
		return err
	})
	if err != nil {
		return errdefs.WithHint(fmt.Errorf("waiting for the Kubernetes API server: %w", err), "check the node containers with 'docker ps'")
	}
	rep.Info("cluster", "Kubernetes "+version+" is ready")
	return nil
}

func (e *Engine) applyModules(ctx context.Context, cl Cluster, bp *blueprint.Lab, plan *Plan, rep Reporter, step func(string, string)) ([]string, error) {
	name := bp.Metadata.Name
	tasks := make([]Task, 0, len(plan.selection.Modules))
	for _, m := range plan.selection.Modules {
		var deps []string
		for _, d := range m.Spec.DependsOn {
			if plan.selection.Has(d) {
				deps = append(deps, d)
			}
		}
		tasks = append(tasks, Task{ID: m.Name(), Deps: deps, Run: func(ctx context.Context) error {
			stepName := "module/" + m.Name()
			if _, changed := plan.moduleAction(m.Name()); !changed {
				return nil
			}
			cfg := bp.Spec.Modules[m.Name()]
			if err := e.installModule(ctx, cl, m, plan.rc, cfg, rep); err != nil {
				return err
			}
			rep.Info(stepName, "ready")
			return nil
		}})
	}
	var failed []string
	var mu sync.Mutex
	_, err := RunDAG(ctx, tasks, e.d.Parallelism,
		func(id string) {
			if a, ok := plan.moduleAction(id); ok {
				rep.Infof("module/"+id, "%s (%s)", a.Kind, a.Reason)
			}
		},
		func(id string, r TaskResult) {
			stepName := "module/" + id
			rec := lab.ModuleRecord{Module: id, ConfigHash: plan.hashes[id], Version: moduleVersion(e.d.Catalog, bp, id)}
			switch r.State {
			case TaskSucceeded:
				rec.Status = lab.ModuleInstalled
				step(stepName, "done")
			case TaskSkipped:
				rec.Status, rec.Message, rec.ConfigHash = lab.ModuleSkipped, r.Err.Error(), ""
				rep.Warn(stepName, "skipped: "+r.Err.Error())
				mu.Lock()
				failed = append(failed, id)
				mu.Unlock()
			default:
				rec.Status, rec.ConfigHash = lab.ModuleFailed, ""
				if r.Err != nil {
					rec.Message = r.Err.Error()
				}
				rep.Error(stepName, "failed: "+rec.Message)
				mu.Lock()
				failed = append(failed, id)
				mu.Unlock()
			}
			if err := e.d.Store.PutModule(context.WithoutCancel(ctx), name, rec); err != nil {
				e.d.Log.Warn("recording module state failed", "module", id, "err", err)
			}
		})
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return failed, ctx.Err()
	}
	slices.Sort(failed)
	return failed, nil
}

func moduleVersion(c *module.Catalog, bp *blueprint.Lab, name string) string {
	if v := bp.Spec.Modules[name].Version; v != "" {
		return v
	}
	if m, err := c.Module(name); err == nil {
		return m.Version()
	}
	return ""
}

// manifestRetry tolerates admission webhooks that are not serving yet right
// after their chart reports ready (a common race with cert-manager).
var manifestRetry = retry.Policy{Initial: 2 * time.Second, Max: 10 * time.Second, MaxElapsed: 3 * time.Minute}

func (e *Engine) manifests(ctx context.Context, m *module.Module, rc module.RenderContext, phase string) ([]*unstructured.Unstructured, error) {
	var objs []*unstructured.Unstructured
	for _, src := range m.ManifestsFor(phase) {
		var data []byte
		var err error
		if src.File != "" {
			data, err = e.d.Catalog.RenderManifestFile(m, src.File, rc)
		} else {
			data, err = e.d.Fetcher.Fetch(ctx, src.URL, src.SHA256)
		}
		if err != nil {
			return nil, err
		}
		decoded, err := kube.DecodeManifests(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", m.Name(), err)
		}
		objs = append(objs, decoded...)
	}
	return objs, nil
}

func (e *Engine) installModule(ctx context.Context, cl Cluster, m *module.Module, rc module.RenderContext, cfg blueprint.ModuleConfig, rep Reporter) error {
	stepName := "module/" + m.Name()
	ns := m.Spec.Namespace
	ctx, cancel := context.WithTimeout(ctx, m.Timeout()+5*time.Minute)
	defer cancel()

	pre, err := e.manifests(ctx, m, rc, module.PhasePre)
	if err != nil {
		return err
	}
	if len(pre) > 0 {
		pre = append([]*unstructured.Unstructured{namespaceObject(ns)}, pre...)
		if err := retry.Do(ctx, manifestRetry, func(ctx context.Context) error { return cl.Apply(ctx, pre, ns) }); err != nil {
			return err
		}
	}
	if h := m.Spec.Helm; h != nil {
		vals, err := e.d.Catalog.Values(m, rc, cfg.Values)
		if err != nil {
			return err
		}
		version := h.Version
		if cfg.Version != "" {
			version = cfg.Version
		}
		rep.Infof(stepName, "helm chart %s@%s", h.Chart, version)
		_, outcome, err := cl.HelmApply(ctx, helmx.Request{
			ReleaseName: m.ReleaseName(), Namespace: ns,
			Chart:  helmx.Chart{Repo: h.Repo, Name: h.Chart, Version: version},
			Values: vals, Wait: true, Timeout: m.Timeout(),
		})
		if err != nil {
			return err
		}
		rep.Infof(stepName, "helm release %s", outcome)
	}
	post, err := e.manifests(ctx, m, rc, module.PhasePost)
	if err != nil {
		return err
	}
	if len(post) > 0 {
		toApply := post
		if len(pre) == 0 && m.Spec.Helm == nil {
			// Nothing created the module's namespace yet.
			toApply = append([]*unstructured.Unstructured{namespaceObject(ns)}, post...)
		}
		if err := retry.Do(ctx, manifestRetry, func(ctx context.Context) error { return cl.Apply(ctx, toApply, ns) }); err != nil {
			return err
		}
		wctx, wcancel := context.WithTimeout(ctx, m.Timeout())
		defer wcancel()
		if err := cl.WaitReady(wctx, post, ns, func(p []kube.ObjectStatus) {
			if len(p) > 0 {
				rep.Debug(stepName, "waiting for "+p[0].String())
			}
		}); err != nil {
			return err
		}
	}
	routes, off := Routes(m, rc.Domain, cfg.Values)
	if len(routes) > 0 {
		if err := retry.Do(ctx, manifestRetry, func(ctx context.Context) error { return cl.Apply(ctx, routes, ns) }); err != nil {
			return fmt.Errorf("publishing endpoints: %w", err)
		}
	}
	if len(off) > 0 {
		// Components turned off through values lose their published routes.
		if err := cl.Delete(ctx, off, ns); err != nil {
			return fmt.Errorf("removing endpoints of disabled components: %w", err)
		}
	}
	return nil
}

func (e *Engine) uninstallModule(ctx context.Context, cl Cluster, name string, rc module.RenderContext) error {
	m, err := e.d.Catalog.Module(name)
	if err != nil {
		e.d.Log.Warn("removing a module that left the catalog; only its record is dropped", "module", name)
		return nil //nolint:nilerr // nothing to uninstall without its definition
	}
	ns := m.Spec.Namespace
	var errs []error
	routes, off := Routes(m, rc.Domain, nil)
	errs = append(errs, cl.Delete(ctx, append(routes, off...), ns))
	if post, err := e.manifests(ctx, m, rc, module.PhasePost); err == nil {
		errs = append(errs, cl.Delete(ctx, post, ns))
	}
	if m.Spec.Helm != nil {
		errs = append(errs, cl.HelmUninstall(ctx, m.ReleaseName(), ns, m.Timeout()))
	}
	if pre, err := e.manifests(ctx, m, rc, module.PhasePre); err == nil {
		errs = append(errs, cl.Delete(ctx, pre, ns))
	}
	return errors.Join(errs...)
}

func namespaceObject(name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion("v1")
	u.SetKind("Namespace")
	u.SetName(name)
	return u
}

// checkCapacity compares the lab's memory needs with the container engine.
// CPU is not checked: kind nodes share the engine's CPUs and Kubernetes
// tolerates CPU overcommit, while memory overcommit leads to OOM kills.
func (e *Engine) checkCapacity(ctx context.Context, bp *blueprint.Lab, plan *Plan, force bool) error {
	nodes := int64(bp.Spec.Nodes.ControlPlanes + bp.Spec.Nodes.Workers)
	const nodeOverhead, controlPlaneOverhead = 384 << 20, 1 << 30
	need := plan.MemoryBytes + nodes*nodeOverhead + int64(bp.Spec.Nodes.ControlPlanes)*controlPlaneOverhead
	if budget := bp.BudgetMemoryBytes(); budget > 0 && plan.MemoryBytes > budget && !force {
		return errdefs.WithHint(errdefs.Newf(errdefs.KindFailedPrecondition,
			"the selected modules request %.1f GiB, above the blueprint budget of %s", gibs(plan.MemoryBytes), bp.Spec.Budget.Memory),
			"remove profiles, raise spec.budget.memory, or pass --force")
	}
	if e.d.Capacity == nil || force {
		return nil
	}
	info, err := e.d.Capacity(ctx)
	if err != nil {
		return err
	}
	_, mem := info.EffectiveResources()
	if mem > 0 && need > mem*9/10 {
		return errdefs.WithHint(errdefs.Newf(errdefs.KindFailedPrecondition,
			"this lab needs about %.1f GiB of memory but %s only has %.1f GiB", gibs(need), info.Provider, gibs(mem)),
			doctor.ResizeHint(info, doctor.RecommendedCPUs, int(gibs(need)+2))+" (or pass --force)")
	}
	return nil
}

func gibs(b int64) float64 { return float64(b) / (1 << 30) }
