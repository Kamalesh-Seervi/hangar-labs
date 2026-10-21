package helmx

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/chart/common"
	chartv2 "helm.sh/helm/v4/pkg/chart/v2"
	chartutil "helm.sh/helm/v4/pkg/chart/v2/util"
	helmkube "helm.sh/helm/v4/pkg/kube"
	kubefake "helm.sh/helm/v4/pkg/kube/fake"
	"helm.sh/helm/v4/pkg/registry"
	rcommon "helm.sh/helm/v4/pkg/release/common"
	rspb "helm.sh/helm/v4/pkg/release/v1"
	repo "helm.sh/helm/v4/pkg/repo/v1"
	"helm.sh/helm/v4/pkg/storage"
	"helm.sh/helm/v4/pkg/storage/driver"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
)

// packageChart writes a small chart archive and returns its path.
func packageChart(t *testing.T, dir, version string) string {
	t.Helper()
	ch := &chartv2.Chart{
		Metadata: &chartv2.Metadata{APIVersion: "v2", Name: "demo", Version: version, AppVersion: "1.2.3", Type: "application"},
		Templates: []*common.File{{
			Name: "templates/configmap.yaml",
			Data: []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}\ndata:\n  greeting: {{ .Values.greeting | quote }}\n"),
		}},
		Values: map[string]any{"greeting": "hello"},
	}
	path, err := chartutil.Save(ch, dir)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

type memCluster struct {
	store *storage.Storage
	kube  helmkube.Interface
}

func newMemClient(t *testing.T, kc helmkube.Interface) (*Client, *memCluster) {
	t.Helper()
	if kc == nil {
		kc = &kubefake.PrintingKubeClient{Out: io.Discard, LogOutput: io.Discard}
	}
	mc := &memCluster{store: storage.Init(driver.NewMemory()), kube: kc}
	rc, err := registry.NewClient(registry.ClientOptWriter(io.Discard))
	if err != nil {
		t.Fatal(err)
	}
	factory := func(string) (*action.Configuration, error) {
		cfg := action.NewConfiguration(action.ConfigurationSetLogger(slog.DiscardHandler))
		cfg.Releases = mc.store
		cfg.KubeClient = mc.kube
		cfg.Capabilities = common.DefaultCapabilities
		cfg.RegistryClient = rc
		return cfg, nil
	}
	return NewWithConfig(factory, t.TempDir(), nil), mc
}

func (m *memCluster) setStatus(t *testing.T, name string, s rcommon.Status) {
	t.Helper()
	last, err := m.store.Last(name)
	if err != nil {
		t.Fatal(err)
	}
	rel := last.(*rspb.Release)
	rel.Info.Status = s
	if err := m.store.Update(rel); err != nil {
		t.Fatal(err)
	}
}

// addPendingRevision simulates an upgrade interrupted mid-flight: the previous
// revision stays deployed and a new revision is left pending.
func (m *memCluster) addPendingRevision(t *testing.T, name string, s rcommon.Status) {
	t.Helper()
	last, err := m.store.Last(name)
	if err != nil {
		t.Fatal(err)
	}
	cur := last.(*rspb.Release)
	next := *cur
	info := *cur.Info
	info.Status = s
	next.Info = &info
	next.Version = cur.Version + 1
	if err := m.store.Create(&next); err != nil {
		t.Fatal(err)
	}
}

func request(chartPath string, values map[string]any) Request {
	return Request{ReleaseName: "demo", Namespace: "demo", Chart: Chart{Name: chartPath}, Values: values, Wait: true}
}

func TestApplyInstallUnchangedUpgrade(t *testing.T) {
	t.Parallel()
	c, _ := newMemClient(t, nil)
	chartPath := packageChart(t, t.TempDir(), "0.1.0")
	ctx := t.Context()

	rel, out, err := c.Apply(ctx, request(chartPath, map[string]any{"greeting": "hi"}))
	if err != nil {
		t.Fatal(err)
	}
	if out != OutcomeInstalled || rel.Revision != 1 || rel.Status != "deployed" || rel.Chart != "demo" || rel.ChartVersion != "0.1.0" || rel.AppVersion != "1.2.3" || rel.ConfigHash == "" {
		t.Fatalf("install = %+v, %s", rel, out)
	}

	rel, out, err = c.Apply(ctx, request(chartPath, map[string]any{"greeting": "hi"}))
	if err != nil || out != OutcomeUnchanged || rel.Revision != 1 {
		t.Fatalf("re-apply = %+v, %s, %v", rel, out, err)
	}

	rel, out, err = c.Apply(ctx, request(chartPath, map[string]any{"greeting": "hola"}))
	if err != nil || out != OutcomeUpgraded || rel.Revision != 2 || rel.Status != "deployed" {
		t.Fatalf("upgrade = %+v, %s, %v", rel, out, err)
	}

	st, err := c.Status(ctx, "demo", "demo")
	if err != nil || st.Revision != 2 {
		t.Fatalf("status = %+v, %v", st, err)
	}
}

func TestApplyRecoversStuckReleases(t *testing.T) {
	t.Parallel()
	chartPath := packageChart(t, t.TempDir(), "0.1.0")
	cases := []struct {
		name     string
		prepare  func(t *testing.T, c *Client, m *memCluster)
		want     Outcome
		revision int
	}{
		{"pending install", func(t *testing.T, c *Client, m *memCluster) {
			if _, _, err := c.Apply(t.Context(), request(chartPath, nil)); err != nil {
				t.Fatal(err)
			}
			m.setStatus(t, "demo", rcommon.StatusPendingInstall)
		}, OutcomeReinstalled, 1},
		{"failed first install", func(t *testing.T, c *Client, m *memCluster) {
			if _, _, err := c.Apply(t.Context(), request(chartPath, nil)); err != nil {
				t.Fatal(err)
			}
			m.setStatus(t, "demo", rcommon.StatusFailed)
		}, OutcomeReinstalled, 1},
		{"interrupted upgrade", func(t *testing.T, c *Client, m *memCluster) {
			if _, _, err := c.Apply(t.Context(), request(chartPath, nil)); err != nil {
				t.Fatal(err)
			}
			m.addPendingRevision(t, "demo", rcommon.StatusPendingUpgrade)
		}, OutcomeUpgraded, 4}, // revision 2 is stuck, the rollback is 3, the upgrade 4
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, m := newMemClient(t, nil)
			tc.prepare(t, c, m)
			rel, out, err := c.Apply(t.Context(), request(chartPath, map[string]any{"greeting": "fixed"}))
			if err != nil {
				t.Fatal(err)
			}
			if out != tc.want || rel.Revision != tc.revision || rel.Status != "deployed" {
				t.Fatalf("got %+v, %s; want outcome %s revision %d", rel, out, tc.want, tc.revision)
			}
		})
	}
}

func TestApplyInstallFailure(t *testing.T) {
	t.Parallel()
	kc := &kubefake.FailingKubeClient{
		PrintingKubeClient: kubefake.PrintingKubeClient{Out: io.Discard, LogOutput: io.Discard},
		CreateError:        errors.New("admission webhook denied the request"),
	}
	c, m := newMemClient(t, kc)
	_, _, err := c.Apply(t.Context(), request(packageChart(t, t.TempDir(), "0.1.0"), nil))
	if err == nil || !strings.Contains(err.Error(), "installing demo") {
		t.Fatalf("err = %v", err)
	}
	if revs, _ := m.store.History("demo"); len(revs) != 0 {
		t.Fatalf("a failed install must be rolled back, history = %d", len(revs))
	}
}

func TestApplyValidation(t *testing.T) {
	t.Parallel()
	c, _ := newMemClient(t, nil)
	if _, _, err := c.Apply(t.Context(), Request{}); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("err = %v", err)
	}
	if _, err := c.Status(t.Context(), "missing", "demo"); !errdefs.IsNotFound(err) {
		t.Fatalf("status err = %v", err)
	}
	if err := c.Uninstall(t.Context(), "missing", "demo", 0); err != nil {
		t.Fatalf("uninstalling a missing release must succeed: %v", err)
	}
}

func TestUninstall(t *testing.T) {
	t.Parallel()
	c, m := newMemClient(t, nil)
	if _, _, err := c.Apply(t.Context(), request(packageChart(t, t.TempDir(), "0.1.0"), nil)); err != nil {
		t.Fatal(err)
	}
	if err := c.Uninstall(t.Context(), "demo", "demo", 0); err != nil {
		t.Fatal(err)
	}
	if revs, _ := m.store.History("demo"); len(revs) != 0 {
		t.Fatalf("history after uninstall = %d", len(revs))
	}
}

func TestConfigHash(t *testing.T) {
	t.Parallel()
	ch := Chart{Repo: "https://charts.example", Name: "demo", Version: "1.0.0"}
	a, _ := ConfigHash(ch, map[string]any{"a": 1, "b": map[string]any{"c": true, "d": "x"}})
	b, _ := ConfigHash(ch, map[string]any{"b": map[string]any{"d": "x", "c": true}, "a": 1})
	if a != b || len(a) != 32 {
		t.Fatalf("hash must ignore key order and fit a label: %q %q", a, b)
	}
	ch.Version = "1.0.1"
	if c, _ := ConfigHash(ch, map[string]any{"a": 1, "b": map[string]any{"c": true, "d": "x"}}); c == a {
		t.Fatal("hash must change with the chart version")
	}
}

func TestRemoteChartsAreCached(t *testing.T) {
	t.Parallel()
	repoDir := t.TempDir()
	packageChart(t, repoDir, "0.1.0")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.FileServer(http.Dir(repoDir)).ServeHTTP(w, r)
	}))
	defer srv.Close()
	idx, err := repo.IndexDirectory(repoDir, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.WriteFile(filepath.Join(repoDir, "index.yaml"), 0o644); err != nil {
		t.Fatal(err)
	}

	c, _ := newMemClient(t, nil)
	req := Request{ReleaseName: "demo", Namespace: "demo", Chart: Chart{Repo: srv.URL, Name: "demo", Version: "0.1.0"}}
	if _, out, err := c.Apply(t.Context(), req); err != nil || out != OutcomeInstalled {
		t.Fatalf("install from repo: %s, %v", out, err)
	}
	first := hits.Load()
	if first == 0 {
		t.Fatal("expected downloads from the repository")
	}

	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			r := req
			r.ReleaseName = "demo-" + string(rune('a'+i))
			if _, _, err := c.Apply(context.WithoutCancel(t.Context()), r); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if hits.Load() != first {
		t.Fatalf("pinned charts must come from the cache (%d extra requests)", hits.Load()-first)
	}

	req.Chart.Version = "9.9.9"
	if _, _, err := c.Apply(t.Context(), req); !errdefs.IsNotFound(err) || len(errdefs.Hints(err)) == 0 {
		t.Fatalf("missing version err = %v (kind %v)", err, errdefs.KindOf(err))
	}
}

func TestChartString(t *testing.T) {
	t.Parallel()
	if s := (Chart{Repo: "https://argoproj.github.io/argo-helm/", Name: "argo-cd", Version: "9.0.0"}).String(); s != "https://argoproj.github.io/argo-helm/argo-cd@9.0.0" {
		t.Fatal(s)
	}
	if s := (Chart{Name: "oci://ghcr.io/x/y"}).String(); s != "oci://ghcr.io/x/y" {
		t.Fatal(s)
	}
}
