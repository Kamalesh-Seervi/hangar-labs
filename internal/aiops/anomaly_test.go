package aiops

import (
	"context"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/aiops/signals"
)

type fakeMetrics struct {
	byQuery map[string][]signals.Series
	queries []string
}

func (f *fakeMetrics) QueryRange(_ context.Context, q string, _, _ time.Time, _ time.Duration) ([]signals.Series, error) {
	f.queries = append(f.queries, q)
	return f.byQuery[q], nil
}

func signalByRule(t *testing.T, rule string) *metricSignal {
	t.Helper()
	for i := range metricSignals {
		if metricSignals[i].rule == rule {
			return &metricSignals[i]
		}
	}
	t.Fatalf("no signal %s", rule)
	return nil
}

// anomalyFixture is a lab two hours into its life: web runs a new pod
// (its predecessor from the previous rollout is gone), api and db are
// steady, and a kube-system pod is busy.
func anomalyFixture(now time.Time) *Snapshot {
	ctrl := true
	limit := resource.MustParse("256Mi")
	pod := func(ns, name, ownerKind, owner string, mem *resource.Quantity) corev1.Pod {
		p := corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, OwnerReferences: []metav1.OwnerReference{{Kind: ownerKind, Name: owner, Controller: &ctrl}}},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning, StartTime: &metav1.Time{Time: now.Add(-20 * time.Minute)}},
		}
		if mem != nil {
			p.Spec.Containers[0].Resources.Limits = corev1.ResourceList{corev1.ResourceMemory: *mem}
		}
		return p
	}
	rs := func(ns, name, dep string) appsv1.ReplicaSet {
		return appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: dep, Controller: &ctrl}}}}
	}
	dep := func(ns, name string) appsv1.Deployment {
		return appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
	}
	return &Snapshot{
		Target: "lab", At: now,
		Pods: []corev1.Pod{
			pod("shop", "web-7f9c6d5b8d-new01", "ReplicaSet", "web-7f9c6d5b8d", &limit),
			pod("shop", "api-6d8f7c9b5-abcde", "ReplicaSet", "api-6d8f7c9b5", nil),
			pod("shop", "db-0", "StatefulSet", "db", nil),
			pod("kube-system", "etcd-lab", "Node", "lab", nil),
		},
		Deployments:  []appsv1.Deployment{dep("shop", "web"), dep("shop", "api")},
		ReplicaSets:  []appsv1.ReplicaSet{rs("shop", "web-7f9c6d5b8d", "web"), rs("shop", "api-6d8f7c9b5", "api")},
		StatefulSets: []appsv1.StatefulSet{{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "db"}}},
	}
}

func TestDetectAnomalies(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 5, 1, 12, 0, 30, 0, time.UTC)
	cfg := AnomalyConfig{}.withDefaults()
	end := now.Truncate(cfg.Step)
	start := end.Add(-cfg.Lookback)
	n := int(cfg.Lookback/cfg.Step) + 1
	r := rand.New(rand.NewPCG(7, 9))
	noise := func(scale float64) float64 { return (r.Float64() - 0.5) * scale }
	series := func(ns, pod string, f func(i int) float64) signals.Series {
		s := signals.Series{Labels: map[string]string{"namespace": ns, "pod": pod}}
		for i := range n {
			if v := f(i); !math.IsNaN(v) {
				s.Points = append(s.Points, signals.Point{T: start.Add(time.Duration(i) * cfg.Step), V: v})
			}
		}
		return s
	}
	const mi = 1 << 20
	oldWeb, newWeb := "web-5d4c3b2a19-old01", "web-7f9c6d5b8d-new01"
	before := func(cut int, f func(i int) float64) func(int) float64 {
		return func(i int) float64 {
			if i < cut {
				return f(i)
			}
			return math.NaN()
		}
	}
	after := func(cut int, f func(i int) float64) func(int) float64 {
		return func(i int) float64 {
			if i >= cut {
				return f(i)
			}
			return math.NaN()
		}
	}
	src := &fakeMetrics{byQuery: map[string][]signals.Series{
		signalByRule(t, RuleAnomalyCPU).query: {
			// web: the old pod idled at 50m; the new one (from step 100)
			// idles too, until the last five minutes at 300m.
			series("shop", oldWeb, before(100, func(int) float64 { return 0.05 + noise(0.01) })),
			series("shop", newWeb, after(100, func(i int) float64 {
				if i >= n-5 {
					return 0.3 + noise(0.01)
				}
				return 0.05 + noise(0.01)
			})),
			// api: noisy, with a single spike at the end.
			series("shop", "api-6d8f7c9b5-abcde", func(i int) float64 {
				if i == n-1 {
					return 0.5
				}
				return 0.1 + noise(0.04)
			}),
			// db drifts slowly from 50m to 150m.
			series("shop", "db-0", func(i int) float64 { return 0.05 + 0.1*float64(i)/float64(n) + noise(0.005) }),
			// kube-system is busy, and none of the user's business.
			series("kube-system", "etcd-lab", func(i int) float64 {
				if i >= n-5 {
					return 2
				}
				return 0.1
			}),
		},
		signalByRule(t, RuleAnomalyMemory).query: {
			// web leaks 2 MiB a minute for the last hour toward its 256 MiB limit.
			series("shop", newWeb, func(i int) float64 {
				if i < 60 {
					return 100 * mi
				}
				return float64(100+2*(i-60)) * mi
			}),
			series("shop", "db-0", func(int) float64 { return 300*mi + noise(mi) }),
		},
		signalByRule(t, RuleAnomalyErrors).query: {
			series("shop", newWeb, func(i int) float64 {
				if i >= n-5 {
					return 3
				}
				return 0
			}),
		},
		signalByRule(t, RuleAnomalyErrors).denom: {
			series("shop", newWeb, func(int) float64 { return 10 }),
			series("shop", "api-6d8f7c9b5-abcde", func(i int) float64 {
				if i >= n-5 {
					return 0
				}
				return 5 + noise(0.5)
			}),
		},
		signalByRule(t, RuleAnomalyTraffic).query: {
			series("shop", newWeb, func(int) float64 { return 10 + noise(1) }),
			series("shop", "api-6d8f7c9b5-abcde", func(i int) float64 {
				if i >= n-5 {
					return 0
				}
				return 5 + noise(0.5)
			}),
		},
	}}

	findings, err := DetectAnomalies(t.Context(), src, anomalyFixture(now), now, AnomalyConfig{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Finding{}
	for _, f := range findings {
		got[f.Rule+" "+f.Workload.String()] = f
	}
	for _, want := range []string{
		RuleAnomalyCPU + " Deployment shop/web",
		RuleAnomalyErrors + " Deployment shop/web",
		RuleMemoryLeak + " Deployment shop/web",
		RuleAnomalyTraffic + " Deployment shop/api",
	} {
		if _, ok := got[want]; !ok {
			t.Errorf("missing %s", want)
		}
	}
	// A steady leak is a drift, which the EWMA baseline follows: it is
	// reported once, as a trend toward the limit, not as a level shift.
	if len(findings) != 4 {
		for _, f := range findings {
			t.Logf("%s: %s", f.Rule, f.Title)
		}
		t.Fatalf("%d findings, want 4 (none for a single spike, a slow drift or kube-system)", len(findings))
	}

	cpu := got[RuleAnomalyCPU+" Deployment shop/web"]
	if !strings.HasPrefix(cpu.Title, "CPU usage of Deployment shop/web is 29") || !strings.Contains(cpu.Title, "m CPU, usually 5") || cpu.Severity != SeverityWarning ||
		!cpu.Since.Equal(start.Add(time.Duration(n-5)*cfg.Step)) || !strings.HasPrefix(cpu.Evidence[2], "PromQL: sum by (namespace, pod)") {
		t.Errorf("cpu = %+v", cpu)
	}
	if e := got[RuleAnomalyErrors+" Deployment shop/web"]; !strings.HasPrefix(e.Title, "HTTP error rate of Deployment shop/web is 30.") ||
		!strings.HasSuffix(e.Title, "usually 0.0%") || !strings.Contains(e.Evidence[2], ") / (") {
		t.Errorf("errors = %+v", e)
	}
	if l := got[RuleMemoryLeak+" Deployment shop/web"]; l.Title != "Memory of Deployment shop/web grows 2 MiB/min and reaches its 256 MiB limit in about 18m" ||
		l.Severity != SeverityWarning {
		t.Errorf("leak = %+v", l)
	}
	if d := got[RuleAnomalyTraffic+" Deployment shop/api"]; !strings.HasPrefix(d.Title, "Request rate of Deployment shop/api dropped to 0/s, usually ") {
		t.Errorf("traffic = %+v", d)
	}

	// Correlated, web's anomalies form one problem titled by the leak.
	for _, g := range Correlate(findings) {
		if g.Key == "Deployment shop/web" && !strings.HasPrefix(g.Title, "Memory of Deployment shop/web grows") {
			t.Errorf("web problem = %q", g.Title)
		}
	}
	if !strings.Contains(strings.Join(src.queries, "\n"), signalByRule(t, RuleAnomalyThrottled).query) {
		t.Error("every signal must be queried")
	}
}

func TestAnomaliesNeedHistory(t *testing.T) {
	t.Parallel()
	now := time.Date(2024, 5, 1, 12, 0, 0, 0, time.UTC)
	// Ten minutes of data are not enough to call anything unusual.
	s := signals.Series{Labels: map[string]string{"namespace": "shop", "pod": "web-7f9c6d5b8d-new01"}}
	for i := range 10 {
		v := 0.05
		if i >= 5 {
			v = 1
		}
		s.Points = append(s.Points, signals.Point{T: now.Add(time.Duration(i-9) * time.Minute), V: v})
	}
	src := &fakeMetrics{byQuery: map[string][]signals.Series{signalByRule(t, RuleAnomalyCPU).query: {s}}}
	findings, err := DetectAnomalies(t.Context(), src, anomalyFixture(now), now, AnomalyConfig{})
	if err != nil || len(findings) != 0 {
		t.Fatalf("findings = %+v, %v", findings, err)
	}
}

type failingMetrics struct{}

func (failingMetrics) QueryRange(context.Context, string, time.Time, time.Time, time.Duration) ([]signals.Series, error) {
	return nil, context.DeadlineExceeded
}

func TestAnomalyErrorsAndHelpers(t *testing.T) {
	t.Parallel()
	now := time.Now()
	findings, err := DetectAnomalies(t.Context(), failingMetrics{}, anomalyFixture(now), now, AnomalyConfig{})
	if err == nil || len(findings) != 0 || !strings.Contains(err.Error(), RuleAnomalyCPU) {
		t.Fatalf("failing source = %v, %v", findings, err)
	}

	r := newPodResolver(newIndex(anomalyFixture(now)))
	for pod, want := range map[string]string{
		"web-7f9c6d5b8d-new01": "Deployment shop/web",
		"web-5d4c3b2a19-old01": "Deployment shop/web",
		"api-6d8f7c9b5-zzzzz":  "Deployment shop/api",
		"db-0":                 "StatefulSet shop/db",
		"db-12":                "StatefulSet shop/db",
		"web-extra":            "",
		"cache-5d4c3b2a19-xyz": "",
	} {
		ref, ok := r.workload("shop", pod)
		if got := ref.String(); ok != (want != "") || (ok && got != want) {
			t.Errorf("workload(%s) = %q, %v; want %q", pod, got, ok, want)
		}
	}
	if _, ok := r.workload("kube-system", "etcd-lab"); ok {
		t.Error("infrastructure namespaces are skipped")
	}
	if l := r.memoryLimit(ObjectRef{Kind: "Deployment", Namespace: "shop", Name: "web"}); l != 256<<20 {
		t.Errorf("limit = %v", l)
	}
	if l := r.memoryLimit(ObjectRef{Kind: "Deployment", Namespace: "shop", Name: "api"}); l != 0 {
		t.Errorf("unlimited = %v", l)
	}
	for _, tc := range []struct {
		u    unit
		v    float64
		want string
	}{
		{unitCores, 0.25, "250m CPU"},
		{unitCores, 1.5, "1.50 CPU"},
		{unitBytes, 3 << 30, "3.0 GiB"},
		{unitBytes, 5 << 20, "5 MiB"},
		{unitRatio, 0.123, "12.3%"},
		{unitSeconds, 0.08, "80ms"},
		{unitSeconds, 1.25, "1.25s"},
		{unitRate, 12, "12/s"},
	} {
		if got := format(tc.u, tc.v); got != tc.want {
			t.Errorf("format(%v) = %q, want %q", tc.v, got, tc.want)
		}
	}
	if s := sparkline([]float64{0, 1, math.NaN(), 2}, unitRate); s != "▁▄ █ (0/s – 2/s)" {
		t.Errorf("sparkline = %q", s)
	}
	if sparkline([]float64{math.NaN()}, unitRate) != "(no data)" {
		t.Error("empty sparkline")
	}
}

func BenchmarkDetectAnomalies(b *testing.B) {
	now := time.Date(2024, 5, 1, 12, 0, 0, 0, time.UTC)
	snap := anomalyFixture(now)
	var pods []signals.Series
	for p := range 200 {
		s := signals.Series{Labels: map[string]string{"namespace": "shop", "pod": "web-5d4c3b2a19-" + string(rune('a'+p%26)) + "bcd" + string(rune('a'+p/26))}}
		for i := range 121 {
			s.Points = append(s.Points, signals.Point{T: now.Add(time.Duration(i-120) * time.Minute), V: 0.1})
		}
		pods = append(pods, s)
	}
	src := &fakeMetrics{byQuery: map[string][]signals.Series{}}
	for _, sig := range metricSignals {
		src.byQuery[sig.query] = pods
		src.byQuery[sig.denom] = pods
	}
	b.ReportAllocs()
	for b.Loop() {
		src.queries = src.queries[:0]
		if _, err := DetectAnomalies(b.Context(), src, snap, now, AnomalyConfig{}); err != nil {
			b.Fatal(err)
		}
	}
}

// TestSignalQueriesParse sends every signal query to a real Prometheus
// (HANGAR_PROMQL_URL, e.g. http://127.0.0.1:9090) to catch PromQL errors.
func TestSignalQueriesParse(t *testing.T) {
	base := os.Getenv("HANGAR_PROMQL_URL")
	if base == "" {
		t.Skip("set HANGAR_PROMQL_URL to a Prometheus to check the queries")
	}
	end := time.Now()
	for _, sig := range metricSignals {
		for _, q := range []string{sig.query, sig.denom} {
			if q == "" {
				continue
			}
			u := base + "/api/v1/query_range?" + url.Values{
				"query": {q}, "start": {strconv.FormatInt(end.Add(-time.Hour).Unix(), 10)}, "end": {strconv.FormatInt(end.Unix(), 10)}, "step": {"60"},
			}.Encode()
			resp, err := http.Get(u) //nolint:gosec,noctx // test against a URL the developer chose
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if _, err := signals.DecodeProm(body); err != nil {
				t.Errorf("%s: %v\n%s", sig.rule, err, q)
			}
		}
	}
}
