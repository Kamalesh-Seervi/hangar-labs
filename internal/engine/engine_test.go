package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/container"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/fsutil"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/helmx"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/kube"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/lab"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/module"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/pki"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/provider"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/store"
)

// ---- fakes -----------------------------------------------------------------

type fakeProvider struct {
	mu         sync.Mutex
	clusters   map[string]*provider.Status
	created    []provider.ClusterSpec
	mirrors    []provider.Mirror
	calls      []string
	failNext   error
	failExport error
}

func newFakeProvider() *fakeProvider { return &fakeProvider{clusters: map[string]*provider.Status{}} }

func (p *fakeProvider) record(c string) { p.calls = append(p.calls, c) }

func (p *fakeProvider) Name() string { return "fake" }

func (p *fakeProvider) Create(_ context.Context, spec provider.ClusterSpec, progress provider.Progress) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.record("create " + spec.Name)
	if p.failNext != nil {
		err := p.failNext
		p.failNext = nil
		return err
	}
	progress("Ensuring node image")
	p.created = append(p.created, spec)
	p.clusters[spec.Name] = &provider.Status{Exists: true, Nodes: []provider.Node{{Name: spec.Name + "-control-plane", Role: "control-plane", State: provider.NodeRunning}}}
	return nil
}

func (p *fakeProvider) Delete(_ context.Context, name, _ string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.record("delete " + name)
	delete(p.clusters, name)
	return nil
}

func (p *fakeProvider) Status(_ context.Context, name string) (provider.Status, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s, ok := p.clusters[name]; ok {
		return *s, nil
	}
	return provider.Status{}, nil
}

func (p *fakeProvider) setState(name string, st provider.NodeState) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.clusters[name].Nodes {
		p.clusters[name].Nodes[i].State = st
	}
}

func (p *fakeProvider) Stop(_ context.Context, name string) error {
	p.record("stop " + name)
	p.setState(name, provider.NodeStopped)
	return nil
}

func (p *fakeProvider) Start(_ context.Context, name string) error {
	p.record("start " + name)
	p.setState(name, provider.NodeRunning)
	return nil
}

func (p *fakeProvider) ExportKubeconfig(_ context.Context, name, path string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.record("export " + name)
	if p.failExport != nil {
		return p.failExport
	}
	return os.WriteFile(path, []byte("apiVersion: v1\nkind: Config\n"), 0o600)
}

func (p *fakeProvider) ConfigureMirrors(_ context.Context, _ string, m []provider.Mirror) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.mirrors = m
	return nil
}

type fakeCluster struct {
	mu        sync.Mutex
	applied   []string // kind/name in apply order
	deleted   []string
	objects   map[string]*unstructured.Unstructured // last applied, by kind/name
	helm      []helmx.Request
	uninstall []string
	helmFail  map[string]error
	secrets   map[string]map[string][]byte
	// pingFailures makes the next pings fail with an unclassified error.
	pingFailures int
	// skew offsets the API server's clock from the local one.
	skew time.Duration
}

func newFakeCluster() *fakeCluster {
	return &fakeCluster{helmFail: map[string]error{}, secrets: map[string]map[string][]byte{}, objects: map[string]*unstructured.Unstructured{}}
}

func (c *fakeCluster) ServerTime(context.Context) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.skew)
}

func (c *fakeCluster) Ping(context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pingFailures > 0 {
		c.pingFailures--
		return "", errors.New("unknown") // what a starting API server may answer
	}
	return "v1.37.0", nil
}

func (c *fakeCluster) Apply(_ context.Context, objs []*unstructured.Unstructured, _ string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, o := range objs {
		c.applied = append(c.applied, o.GetKind()+"/"+o.GetName())
		c.objects[o.GetKind()+"/"+o.GetName()] = o.DeepCopy()
	}
	return nil
}

func (c *fakeCluster) WaitReady(context.Context, []*unstructured.Unstructured, string, func([]kube.ObjectStatus)) error {
	return nil
}

func (c *fakeCluster) Delete(_ context.Context, objs []*unstructured.Unstructured, _ string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, o := range objs {
		c.deleted = append(c.deleted, o.GetKind()+"/"+o.GetName())
	}
	return nil
}

func (c *fakeCluster) SecretData(_ context.Context, ns, name string) (map[string][]byte, error) {
	if d, ok := c.secrets[ns+"/"+name]; ok {
		return d, nil
	}
	return nil, errdefs.New(errdefs.KindNotFound, "secret not found")
}

func (c *fakeCluster) HelmApply(_ context.Context, req helmx.Request) (helmx.Release, helmx.Outcome, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.helmFail[req.ReleaseName]; err != nil {
		return helmx.Release{}, "", err
	}
	c.helm = append(c.helm, req)
	return helmx.Release{Name: req.ReleaseName, Status: "deployed"}, helmx.OutcomeInstalled, nil
}

func (c *fakeCluster) HelmUninstall(_ context.Context, name, _ string, _ time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.uninstall = append(c.uninstall, name)
	return nil
}

func (c *fakeCluster) helmReleases() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, r := range c.helm {
		out = append(out, r.ReleaseName)
	}
	return out
}

type fakeRegistries struct{ err error }

func (r fakeRegistries) Ensure(context.Context) ([]provider.Mirror, error) {
	return []provider.Mirror{{Registry: "docker.io", Endpoint: "http://hangar-mirror-docker-io:5000"}}, r.err
}

type logReporter struct {
	mu       sync.Mutex
	lines    []string
	progress float64
}

func (r *logReporter) add(level, step, msg string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, level+" "+step+": "+msg)
}
func (r *logReporter) Debug(step, msg string) { r.add("debug", step, msg) }
func (r *logReporter) Info(step, msg string)  { r.add("info", step, msg) }
func (r *logReporter) Infof(step, f string, a ...any) {
	r.add("info", step, strings.TrimSpace(fmtSprintf(f, a...)))
}
func (r *logReporter) Warn(step, msg string)  { r.add("warn", step, msg) }
func (r *logReporter) Error(step, msg string) { r.add("error", step, msg) }
func (r *logReporter) Progress(f float64, step, msg string) {
	r.mu.Lock()
	r.progress = f
	r.mu.Unlock()
	r.add("info", step, msg)
}

func (r *logReporter) contains(s string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.ContainsFunc(r.lines, func(l string) bool { return strings.Contains(l, s) })
}

// ---- test catalog ----------------------------------------------------------

func mod(name, deps, extra string) string {
	return "apiVersion: hangar/v1alpha1\nkind: Module\nmetadata: {name: " + name + ", title: " + name +
		", description: test, category: test}\nspec:\n  namespace: " + name + "\n  dependsOn: [" + deps +
		"]\n  resources: {cpu: 100m, memory: 256Mi}\n" + extra
}

const chart = "  helm: {repo: \"https://charts.example.com\", chart: x, version: 1.0.0, values: values.yaml}\n"

func testCatalog(t *testing.T) *module.Catalog {
	t.Helper()
	fsys := fstest.MapFS{
		"modules/certs/module.yaml":   {Data: []byte(mod("certs", "", chart+"  manifests:\n  - {file: issuer.yaml}\n"))},
		"modules/certs/values.yaml":   {Data: []byte("installCRDs: true\n")},
		"modules/certs/issuer.yaml":   {Data: []byte("apiVersion: v1\nkind: Secret\nmetadata: {name: lab-ca}\ndata: {crt: {{ b64enc .CA.CertPEM }}}\n")},
		"modules/gateway/module.yaml": {Data: []byte(mod("gateway", "certs", "  manifests:\n  - {file: gw.yaml}\n"))},
		"modules/gateway/gw.yaml":     {Data: []byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: gw}\ndata: {domain: {{ .Domain }}}\n")},
		"modules/web/module.yaml": {Data: []byte(mod("web", "gateway", chart+"  manifests:\n  - {file: admin.yaml, phase: pre}\n"+
			"  endpoints:\n  - {name: ui, title: Web, host: web, service: web, port: 80, when: ui.enabled, credentials: {secret: web-admin, usernameKey: user, passwordKey: pass}}\n"))},
		"modules/web/values.yaml":   {Data: []byte("url: {{ url \"web\" }}\n")},
		"modules/web/admin.yaml":    {Data: []byte("apiVersion: v1\nkind: Secret\nmetadata: {name: web-admin}\nstringData: {user: admin, pass: {{ password \"web\" | quote }}}\n")},
		"modules/extra/module.yaml": {Data: []byte(mod("extra", "gateway", chart))},
		"modules/extra/values.yaml": {Data: []byte("{}\n")},
		"profiles/base.yaml":        {Data: []byte("apiVersion: hangar/v1alpha1\nkind: Profile\nmetadata: {name: base, title: B, description: b}\nspec: {modules: [certs, gateway]}\n")},
		"profiles/apps.yaml":        {Data: []byte("apiVersion: hangar/v1alpha1\nkind: Profile\nmetadata: {name: apps, title: A, description: a}\nspec: {modules: [web]}\n")},
		"profiles/extra.yaml":       {Data: []byte("apiVersion: hangar/v1alpha1\nkind: Profile\nmetadata: {name: extra, title: E, description: e}\nspec: {modules: [extra]}\n")},
	}
	c, err := module.Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type env struct {
	eng      *Engine
	prov     *fakeProvider
	cluster  *fakeCluster
	store    *lab.Store
	paths    config.Paths
	capacity int64
}

func newEnv(t *testing.T) *env {
	t.Helper()
	root := t.TempDir()
	paths := config.Paths{ConfigDir: root, StateDir: filepath.Join(root, "state"), CacheDir: filepath.Join(root, "cache")}
	if err := paths.Ensure(); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), paths.DBFile(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	e := &env{prov: newFakeProvider(), cluster: newFakeCluster(), store: lab.NewStore(db), paths: paths, capacity: 32 << 30}
	e.eng = New(Deps{
		Store:      e.store,
		Catalog:    testCatalog(t),
		Provider:   func(blueprint.Provider) (provider.Provider, error) { return e.prov, nil },
		Registries: fakeRegistries{},
		Connect:    func(string) (Cluster, error) { return e.cluster, nil },
		CA: func() (*pki.CA, error) {
			ca, _, err := pki.LoadOrCreate(filepath.Join(paths.StateDir, "ca"), time.Now())
			return ca, err
		},
		Capacity: func(context.Context) (container.Info, error) {
			return container.Info{Engine: container.EngineDocker, Provider: container.ProviderColima, Reachable: true, CPUs: 8, MemoryBytes: e.capacity}, nil
		},
		Paths:      paths,
		PortFree:   func(int) bool { return true },
		APITimeout: 5 * time.Second,
	})
	return e
}

func bp(profiles ...string) *blueprint.Lab {
	l := blueprint.New("dev", profiles...)
	return &l
}

func actions(p *Plan) []string {
	var out []string
	for _, a := range p.Actions {
		out = append(out, string(a.Kind)+" "+a.Target)
	}
	return out
}

// ---- tests -----------------------------------------------------------------

func TestUpCreatesLabAndIsIdempotent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()

	plan, err := e.eng.Plan(ctx, bp("apps"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"create-cluster hangar-dev", "install certs", "install gateway", "install web"}
	if got := actions(plan); !slices.Equal(got, want) || plan.HTTPPort != 80 || plan.HTTPSPort != 443 {
		t.Fatalf("plan = %v (ports %d/%d)", got, plan.HTTPPort, plan.HTTPSPort)
	}

	rep := &logReporter{}
	if _, err := e.eng.Up(ctx, bp("apps"), UpOptions{BlueprintPath: "/x/hangar.yaml"}, rep); err != nil {
		t.Fatalf("up: %v\n%s", err, strings.Join(rep.lines, "\n"))
	}
	if len(e.prov.created) != 1 || e.prov.created[0].Kubeconfig != filepath.Join(e.paths.LabDir("dev"), "kubeconfig") || len(e.prov.mirrors) != 1 {
		t.Fatalf("provider = %+v mirrors = %v", e.prov.created, e.prov.mirrors)
	}
	if got := e.cluster.helmReleases(); !slices.Equal(got, []string{"certs", "web"}) {
		t.Fatalf("helm releases = %v", got)
	}
	applied := strings.Join(e.cluster.applied, ",")
	// web's pre-phase secret is applied before web's chart; its endpoint becomes an HTTPRoute.
	// gateway has only manifests: its namespace is created first.
	if !strings.Contains(applied, "Namespace/web,Secret/web-admin") || !strings.Contains(applied, "HTTPRoute/hangar-ui") ||
		!strings.Contains(applied, "Namespace/gateway,ConfigMap/gw") {
		t.Fatalf("applied = %s", applied)
	}
	if !strings.Contains(e.cluster.helm[1].Values["url"].(string), "https://web.hangar.localhost") {
		t.Fatalf("web values = %v", e.cluster.helm[1].Values)
	}
	rec, err := e.store.Get(ctx, "dev")
	if err != nil || rec.Status != lab.StatusReady || rec.BlueprintPath != "/x/hangar.yaml" {
		t.Fatalf("record = %+v, %v", rec, err)
	}
	mods, _ := e.store.Modules(ctx, "dev")
	if len(mods) != 3 || mods["web"].Status != lab.ModuleInstalled || mods["web"].Version != "1.0.0" || mods["web"].ConfigHash == "" {
		t.Fatalf("modules = %+v", mods)
	}
	if rep.progress != 1 || !rep.contains("Ensuring node image") {
		t.Fatalf("progress = %v\n%s", rep.progress, strings.Join(rep.lines, "\n"))
	}

	plan, err = e.eng.Plan(ctx, bp("apps"))
	if err != nil || plan.HasChanges() || len(plan.Unchanged) != 3 {
		t.Fatalf("second plan = %v unchanged=%v err=%v", actions(plan), plan.Unchanged, err)
	}
	before := len(e.cluster.helmReleases())
	if _, err := e.eng.Up(ctx, bp("apps"), UpOptions{}, &logReporter{}); err != nil {
		t.Fatal(err)
	}
	if len(e.cluster.helmReleases()) != before || len(e.prov.created) != 1 {
		t.Fatal("an unchanged lab must not be re-installed")
	}
}

func TestValuesChangeUpgradesOnlyThatModule(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	if _, err := e.eng.Up(ctx, bp("apps"), UpOptions{}, &logReporter{}); err != nil {
		t.Fatal(err)
	}
	changed := bp("apps")
	changed.Spec.Modules = map[string]blueprint.ModuleConfig{"web": {Values: map[string]any{"replicas": 2}}}
	plan, err := e.eng.Plan(ctx, changed)
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(plan); !slices.Equal(got, []string{"upgrade web"}) {
		t.Fatalf("plan = %v", got)
	}
	versioned := bp("apps")
	versioned.Spec.Modules = map[string]blueprint.ModuleConfig{"certs": {Version: "2.0.0"}}
	plan, _ = e.eng.Plan(ctx, versioned)
	if len(plan.Actions) != 1 || plan.Actions[0].Reason != "version 1.0.0 -> 2.0.0" {
		t.Fatalf("version plan = %+v", plan.Actions)
	}
	if _, err := e.eng.Up(ctx, versioned, UpOptions{}, &logReporter{}); err != nil {
		t.Fatal(err)
	}
	last := e.cluster.helm[len(e.cluster.helm)-1]
	if last.ReleaseName != "certs" || last.Chart.Version != "2.0.0" {
		t.Fatalf("version override not applied: %+v", last.Chart)
	}
}

func TestFailureSkipsDependentsAndIsRepaired(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	e.cluster.helmFail["certs"] = errdefs.New(errdefs.KindDeadlineExceeded, "timed out waiting for cert-manager")
	rep := &logReporter{}
	_, err := e.eng.Up(ctx, bp("apps"), UpOptions{}, rep)
	if err == nil || !strings.Contains(err.Error(), "certs") || len(errdefs.Hints(err)) == 0 {
		t.Fatalf("err = %v", err)
	}
	mods, _ := e.store.Modules(ctx, "dev")
	if mods["certs"].Status != lab.ModuleFailed || mods["gateway"].Status != lab.ModuleSkipped || mods["web"].Status != lab.ModuleSkipped {
		t.Fatalf("modules = %+v", mods)
	}
	if rec, _ := e.store.Get(ctx, "dev"); rec.Status != lab.StatusDegraded {
		t.Fatalf("lab status = %s", rec.Status)
	}

	delete(e.cluster.helmFail, "certs")
	plan, err := e.eng.Plan(ctx, bp("apps"))
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(plan); !slices.Equal(got, []string{"repair certs", "repair gateway", "repair web"}) {
		t.Fatalf("repair plan = %v", got)
	}
	if _, err := e.eng.Up(ctx, bp("apps"), UpOptions{}, &logReporter{}); err != nil {
		t.Fatal(err)
	}
	if rec, _ := e.store.Get(ctx, "dev"); rec.Status != lab.StatusReady {
		t.Fatalf("lab status after repair = %s", rec.Status)
	}
}

func TestDroppedProfileIsRemoved(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	if _, err := e.eng.Up(ctx, bp("apps", "extra"), UpOptions{}, &logReporter{}); err != nil {
		t.Fatal(err)
	}
	plan, err := e.eng.Plan(ctx, bp())
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(plan); !slices.Equal(got, []string{"remove extra", "remove web"}) {
		t.Fatalf("plan = %v", got)
	}
	if _, err := e.eng.Up(ctx, bp(), UpOptions{}, &logReporter{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(e.cluster.uninstall, "web") || !slices.Contains(e.cluster.deleted, "HTTPRoute/hangar-ui") || !slices.Contains(e.cluster.deleted, "Secret/web-admin") {
		t.Fatalf("uninstall = %v deleted = %v", e.cluster.uninstall, e.cluster.deleted)
	}
	if mods, _ := e.store.Modules(ctx, "dev"); len(mods) != 2 {
		t.Fatalf("modules after removal = %v", mods)
	}
}

func TestStoppedClusterIsStartedAndLifecycle(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	if _, err := e.eng.Up(ctx, bp(), UpOptions{}, &logReporter{}); err != nil {
		t.Fatal(err)
	}
	if err := e.eng.Stop(ctx, "dev", &logReporter{}); err != nil {
		t.Fatal(err)
	}
	if rec, _ := e.store.Get(ctx, "dev"); rec.Status != lab.StatusStopped {
		t.Fatalf("status = %s", rec.Status)
	}
	plan, _ := e.eng.Plan(ctx, bp())
	if got := actions(plan); !slices.Equal(got, []string{"start-cluster hangar-dev"}) {
		t.Fatalf("plan = %v", got)
	}
	// A restarting API server answers with odd errors at first: resume waits
	// them out.
	e.cluster.pingFailures = 2
	if err := e.eng.Resume(ctx, "dev", &logReporter{}); err != nil {
		t.Fatal(err)
	}
	if e.cluster.pingFailures != 0 {
		t.Fatal("resume must retry the API server until it answers")
	}
	st, err := e.eng.Status(ctx, "dev")
	if err != nil || !st.Cluster.Running() || st.Lab.Status != lab.StatusReady || len(st.Modules) != 2 || len(st.Missing) != 0 {
		t.Fatalf("status = %+v, %v", st, err)
	}
	if err := e.eng.Destroy(ctx, "dev", &logReporter{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.Get(ctx, "dev"); !errdefs.IsNotFound(err) {
		t.Fatalf("lab record survived destroy: %v", err)
	}
	if !slices.Contains(e.prov.calls, "delete hangar-dev") {
		t.Fatalf("calls = %v", e.prov.calls)
	}
}

func TestClusterCreationFailure(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.prov.failNext = errdefs.New(errdefs.KindUnavailable, "failed to pull image")
	if _, err := e.eng.Up(t.Context(), bp(), UpOptions{}, &logReporter{}); !errdefs.Is(err, errdefs.KindUnavailable) {
		t.Fatalf("err = %v", err)
	}
	rec, err := e.store.Get(t.Context(), "dev")
	if err != nil || rec.Status != lab.StatusFailed || !strings.Contains(rec.Message, "pull") {
		t.Fatalf("record = %+v, %v", rec, err)
	}
	// The next up retries cluster creation.
	plan, _ := e.eng.Plan(t.Context(), bp())
	if actions(plan)[0] != "create-cluster hangar-dev" {
		t.Fatalf("plan = %v", actions(plan))
	}
}

func TestRegistryFailureIsOnlyAWarning(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.eng.d.Registries = fakeRegistries{err: errors.New("registry image pull failed")}
	rep := &logReporter{}
	if _, err := e.eng.Up(t.Context(), bp(), UpOptions{}, rep); err != nil {
		t.Fatal(err)
	}
	if !rep.contains("warn registry: image cache unavailable") {
		t.Fatalf("log = %v", rep.lines)
	}
}

func TestCapacityCheck(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.capacity = 2 << 30
	_, err := e.eng.Up(t.Context(), bp("apps"), UpOptions{}, &logReporter{})
	if !errdefs.Is(err, errdefs.KindFailedPrecondition) || !strings.Contains(strings.Join(errdefs.Hints(err), " "), "colima") {
		t.Fatalf("err = %v hints = %v", err, errdefs.Hints(err))
	}
	if _, err := e.eng.Up(t.Context(), bp("apps"), UpOptions{Force: true}, &logReporter{}); err != nil {
		t.Fatalf("--force must skip the check: %v", err)
	}
	budget := bp("apps")
	budget.Spec.Budget.Memory = "256Mi"
	if _, err := e.eng.Up(t.Context(), budget, UpOptions{}, &logReporter{}); !errdefs.Is(err, errdefs.KindFailedPrecondition) {
		t.Fatalf("budget err = %v", err)
	}
}

func TestConcurrentOperationsConflict(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	l, err := fsutil.TryLock(filepath.Join(e.paths.RunDir(), "lab-dev.lock"), "hangar up dev")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Unlock() }()
	_, err = e.eng.Up(t.Context(), bp(), UpOptions{}, &logReporter{})
	if !errdefs.IsConflict(err) || len(errdefs.Hints(err)) == 0 {
		t.Fatalf("err = %v", err)
	}
}

func TestEndpointsAndCredentials(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.prov = newFakeProvider()
	e.eng.d.PortFree = func(p int) bool { return p >= 8000 } // privileged ports unavailable
	ctx := t.Context()
	if _, err := e.eng.Up(ctx, bp("apps"), UpOptions{}, &logReporter{}); err != nil {
		t.Fatal(err)
	}
	st, err := e.eng.Status(ctx, "dev")
	if err != nil || len(st.Endpoints) != 1 {
		t.Fatalf("status = %+v, %v", st, err)
	}
	ep := st.Endpoints[0]
	if ep.URL != "https://web.hangar.localhost:8443" || !ep.HasCredentials || !ep.Ready {
		t.Fatalf("endpoint = %+v", ep)
	}
	e.cluster.secrets["web/web-admin"] = map[string][]byte{"user": []byte("admin"), "pass": []byte("s3cret")}
	user, pass, err := e.eng.Credentials(ctx, "dev", ep)
	if err != nil || user != "admin" || pass != "s3cret" {
		t.Fatalf("credentials = %q %q %v", user, pass, err)
	}
	if _, err := FindEndpoint(st.Endpoints, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := FindEndpoint(st.Endpoints, "nope"); !errdefs.IsNotFound(err) {
		t.Fatalf("FindEndpoint(nope) = %v", err)
	}
	dup := []Endpoint{{Module: "a", Name: "ui"}, {Module: "b", Name: "ui"}}
	if _, err := FindEndpoint(dup, "ui"); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("ambiguous endpoint = %v", err)
	}
	if ep, err := FindEndpoint(dup, "b/ui"); err != nil || ep.Module != "b" {
		t.Fatalf("qualified endpoint = %+v, %v", ep, err)
	}
}

func TestDisabledComponentHasNoEndpoint(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	l := bp("apps")
	l.Spec.Modules = map[string]blueprint.ModuleConfig{"web": {Values: map[string]any{"ui": map[string]any{"enabled": false}}}}
	if _, err := e.eng.Up(ctx, l, UpOptions{}, &logReporter{}); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(e.cluster.applied, "HTTPRoute/hangar-ui") || !slices.Contains(e.cluster.deleted, "HTTPRoute/hangar-ui") {
		t.Fatalf("the route of a disabled component must be removed, not published: applied %v, deleted %v", e.cluster.applied, e.cluster.deleted)
	}
	st, err := e.eng.Status(ctx, "dev")
	if err != nil || len(st.Endpoints) != 0 {
		t.Fatalf("endpoints = %+v, %v", st.Endpoints, err)
	}

	// Turned back on: published again.
	if _, err := e.eng.Up(ctx, bp("apps"), UpOptions{}, &logReporter{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(e.cluster.applied, "HTTPRoute/hangar-ui") {
		t.Fatalf("applied = %v", e.cluster.applied)
	}
	if st, err = e.eng.Status(ctx, "dev"); err != nil || len(st.Endpoints) != 1 {
		t.Fatalf("endpoints = %+v, %v", st.Endpoints, err)
	}
}

func TestMissingKubeconfigIsRestored(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	if _, err := e.eng.Up(ctx, bp("apps"), UpOptions{}, &logReporter{}); err != nil {
		t.Fatal(err)
	}
	rec, err := e.store.Get(ctx, "dev")
	if err != nil {
		t.Fatal(err)
	}
	exports := func() int {
		n := 0
		for _, c := range e.prov.calls {
			if c == "export hangar-dev" {
				n++
			}
		}
		return n
	}
	// A cleaned-up state directory loses the kubeconfig: it is exported again.
	if err := os.RemoveAll(filepath.Dir(rec.Kubeconfig)); err != nil {
		t.Fatal(err)
	}
	before := exports()
	path, err := e.eng.Kubeconfig(ctx, rec)
	if err != nil || path != rec.Kubeconfig || exports() != before+1 {
		t.Fatalf("restore = %q, %v (exports %d -> %d)", path, err, before, exports())
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("kubeconfig not written: %v", err)
	}
	// A present kubeconfig is used as is.
	if _, err := e.eng.Kubeconfig(ctx, rec); err != nil || exports() != before+1 {
		t.Fatalf("present kubeconfig re-exported: %v", err)
	}
	// Without a cluster to export from, the error says what to check.
	_ = os.Remove(path)
	e.prov.failExport = errors.New("no such cluster")
	_, err = e.eng.Kubeconfig(ctx, rec)
	if err == nil || !strings.Contains(err.Error(), "could not be restored") || !strings.Contains(strings.Join(errdefs.Hints(err), " "), "hangar status") {
		t.Fatalf("unrecoverable = %v", err)
	}
	if _, _, err := e.eng.Credentials(ctx, "dev", Endpoint{Module: "web", Name: "web"}); err == nil {
		t.Fatal("credentials need the kubeconfig")
	}
}

func TestAssignRefs(t *testing.T) {
	t.Parallel()
	eps := []Endpoint{
		{Module: "podinfo", Name: "ui"},
		{Module: "argocd", Name: "ui"},
		{Module: "kps", Name: "grafana"},
		{Module: "kps", Name: "prometheus"},
		{Module: "mon", Name: "grafana"},
		{Module: "mon", Name: "loki"},
	}
	AssignRefs(eps)
	want := []string{"podinfo", "argocd", "kps/grafana", "prometheus", "mon/grafana", "loki"}
	for i, ep := range eps {
		if ep.Ref != want[i] {
			t.Errorf("%s/%s ref = %q, want %q", ep.Module, ep.Name, ep.Ref, want[i])
		}
		if got, err := FindEndpoint(eps, ep.Ref); err != nil || got.Module != ep.Module || got.Name != ep.Name {
			t.Errorf("ref %q resolves to %+v, %v", ep.Ref, got, err)
		}
	}
}

func TestRoutes(t *testing.T) {
	t.Parallel()
	c := testCatalog(t)
	web, _ := c.Module("web")
	routes, off := Routes(web, "hangar.localhost", nil)
	if len(routes) != 1 || len(off) != 0 {
		t.Fatalf("routes = %d, disabled = %d", len(routes), len(off))
	}
	r := routes[0]
	hosts, _, _ := unstructured.NestedStringSlice(r.Object, "spec", "hostnames")
	if r.GetNamespace() != "web" || hosts[0] != "web.hangar.localhost" || r.GetLabels()["hangar.dev/module"] != "web" {
		t.Fatalf("route = %v", r.Object)
	}
	if URL("grafana", "hangar.localhost", 443) != "https://grafana.hangar.localhost" {
		t.Fatal("port 443 must be omitted from URLs")
	}
}

func fmtSprintf(f string, a ...any) string { return fmt.Sprintf(f, a...) }
