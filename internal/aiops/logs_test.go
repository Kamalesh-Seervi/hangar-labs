package aiops

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/aiops/signals"
)

type fakeLogs struct {
	lines map[string][]string // pod or pod+"/previous" -> lines
	reads []string
}

func (f *fakeLogs) PodLogs(_ context.Context, _, pod string, o signals.PodLogOptions) ([]signals.LogLine, error) {
	k := pod
	if o.Previous {
		k += "/previous"
	}
	f.reads = append(f.reads, k)
	raw, ok := f.lines[k]
	if !ok {
		return nil, errors.New("container is waiting to start")
	}
	t0 := time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC)
	out := make([]signals.LogLine, 0, len(raw))
	for i, l := range raw {
		out = append(out, signals.LogLine{T: t0.Add(time.Duration(i) * time.Second), Line: l})
	}
	return out, nil
}

func repeat(n int, line string) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = line
	}
	return out
}

// rolloutFixture is web mid-rollout: revision 6 serves, revision 7 crashes.
func rolloutFixture() *Snapshot {
	ctrl := true
	now := time.Date(2024, 5, 1, 10, 30, 0, 0, time.UTC)
	rs := func(hash, rev string, age time.Duration) appsv1.ReplicaSet {
		return appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{
			Namespace: "shop", Name: "web-" + hash, Labels: map[string]string{"pod-template-hash": hash},
			Annotations:       map[string]string{"deployment.kubernetes.io/revision": rev},
			OwnerReferences:   []metav1.OwnerReference{{Kind: "Deployment", Name: "web", Controller: &ctrl}},
			CreationTimestamp: metav1.NewTime(now.Add(-age)),
		}}
	}
	pod := func(name, hash string, restarts int32, ready bool) corev1.Pod {
		return corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "shop", Name: name, Labels: map[string]string{"pod-template-hash": hash},
				OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-" + hash, Controller: &ctrl}},
			},
			Spec:   corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "app", RestartCount: restarts, Ready: ready}}},
		}
	}
	return &Snapshot{
		Target: "lab", At: now,
		Deployments: []appsv1.Deployment{{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web"}}, {ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "api"}}},
		ReplicaSets: []appsv1.ReplicaSet{rs("6d4f8b7c9a", "6", 48*time.Hour), rs("7c9d5e8f6b", "7", 10*time.Minute)},
		Pods: []corev1.Pod{
			pod("web-6d4f8b7c9a-old01", "6d4f8b7c9a", 0, true),
			pod("web-7c9d5e8f6b-new01", "7c9d5e8f6b", 3, false),
		},
	}
}

func rolloutLogs() *fakeLogs {
	return &fakeLogs{lines: map[string][]string{
		"web-6d4f8b7c9a-old01": append(repeat(20, "GET /healthz 200 3ms"),
			"user alice logged in", "user bob logged in", "WARN cache miss ratio high: 0.42"),
		"web-7c9d5e8f6b-new01": append(repeat(5, "GET /healthz 200 3ms"),
			repeat(6, `{"level":"error","ts":1714557600.5,"msg":"query failed","error":"dial tcp 10.96.0.15:5432: connect: connection refused"}`)...),
		"web-7c9d5e8f6b-new01/previous": {
			"starting web v2.0 on :8080",
			"panic: runtime error: invalid memory address or nil pointer dereference",
			"panic: runtime error: invalid memory address or nil pointer dereference",
		},
	}}
}

func TestMineLogs(t *testing.T) {
	t.Parallel()
	src := rolloutLogs()
	s := rolloutFixture()
	rep, err := MineLogs(t.Context(), src, s, ObjectRef{Kind: "Deployment", Namespace: "shop", Name: "web"}, LogOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(rep.Revisions, ",") != "rev 6,rev 7" || rep.Newest() != "rev 7" || rep.Lines != 37 || len(rep.Pods) != 2 {
		t.Fatalf("report = %+v", rep)
	}
	// Previous logs are read only for the restarting container.
	if strings.Join(src.reads, ",") != "web-6d4f8b7c9a-old01,web-7c9d5e8f6b-new01,web-7c9d5e8f6b-new01/previous" {
		t.Fatalf("reads = %v", src.reads)
	}
	first := rep.Patterns[0]
	if !first.New || !first.Error || first.Count != 6 || first.Template != "error query failed error=dial tcp <*>: connect: connection refused" ||
		first.ByRev["rev 7"] != 6 || first.First.IsZero() {
		t.Fatalf("first pattern = %+v", first)
	}
	byTmpl := map[string]LogPattern{}
	for _, p := range rep.Patterns {
		byTmpl[p.Template] = p
	}
	if h := byTmpl["GET /healthz <*> <*>"]; h.New || h.Error || h.Count != 25 || h.ByRev["rev 6"] != 20 || h.ByRev["rev 7"] != 5 {
		t.Errorf("healthz = %+v", h)
	}
	if p := byTmpl["panic: runtime error: invalid memory address or nil pointer dereference"]; !p.New || !p.Error || p.Count != 2 {
		t.Errorf("panic = %+v", p)
	}
	if u := byTmpl["user <*> logged in"]; u.New || u.Error || u.Count != 2 {
		t.Errorf("user = %+v", u)
	}

	// One pod: no revisions to compare, nothing is new.
	rep, err = MineLogs(t.Context(), rolloutLogs(), s, ObjectRef{Kind: "Pod", Namespace: "shop", Name: "web-6d4f8b7c9a-old01"}, LogOptions{})
	if err != nil || len(rep.Pods) != 1 || rep.Patterns[0].New {
		t.Fatalf("single pod = %+v, %v", rep, err)
	}
	// Unreadable logs become warnings.
	rep, err = MineLogs(t.Context(), &fakeLogs{}, s, ObjectRef{Kind: "Deployment", Namespace: "shop", Name: "web"}, LogOptions{})
	if err != nil || rep.Lines != 0 || len(rep.Warnings) != 3 || !strings.Contains(rep.Warnings[0], "waiting to start") {
		t.Fatalf("unreadable = %+v, %v", rep, err)
	}
	// A workload without pods has nothing to mine.
	rep, err = MineLogs(t.Context(), src, s, ObjectRef{Kind: "Deployment", Namespace: "shop", Name: "api"}, LogOptions{})
	if err != nil || rep.Lines != 0 || len(rep.Revisions) != 0 {
		t.Fatalf("no pods = %+v, %v", rep, err)
	}
}

func TestDetectLogChanges(t *testing.T) {
	t.Parallel()
	findings, err := DetectLogChanges(t.Context(), rolloutLogs(), rolloutFixture())
	if err != nil || len(findings) != 1 {
		t.Fatalf("findings = %+v, %v", findings, err)
	}
	f := findings[0]
	if f.Rule != RuleNewLogErrors || f.Workload.String() != "Deployment shop/web" || f.Severity != SeverityWarning ||
		!strings.HasPrefix(f.Title, `New error log pattern in Deployment shop/web since rev 7: "error query failed error=dial tcp <*>: connect: connection refused" (×6) (+1 more)`) ||
		len(f.Evidence) != 2 || !strings.Contains(f.Evidence[0], "e.g. ") {
		t.Fatalf("finding = %+v", f)
	}

	// Without an older revision running there is nothing to compare.
	s := rolloutFixture()
	s.Pods = s.Pods[1:]
	if findings, err := DetectLogChanges(t.Context(), rolloutLogs(), s); err != nil || len(findings) != 0 {
		t.Fatalf("single revision = %+v, %v", findings, err)
	}
	// Cancellation stops the scan.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	canceled := &cancelingLogs{}
	if _, err := DetectLogChanges(ctx, canceled, rolloutFixture()); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled = %v", err)
	}
}

type cancelingLogs struct{}

func (cancelingLogs) PodLogs(ctx context.Context, _, _ string, _ signals.PodLogOptions) ([]signals.LogLine, error) {
	return nil, ctx.Err()
}

func TestErrorLike(t *testing.T) {
	t.Parallel()
	for tmpl, want := range map[string]bool{
		"E reflector.go:123] watch failed": true,
		"dial tcp <*>: connection refused": true,
		"ERROR something":                  true,
		"GET /healthz <*> <*>":             false,
		"Everything fine":                  false,
		"user <*> logged in":               false,
	} {
		if errorLike(tmpl) != want {
			t.Errorf("errorLike(%q) = %v", tmpl, !want)
		}
	}
}
