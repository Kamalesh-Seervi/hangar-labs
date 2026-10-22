package aiops

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/store"
)

var now = time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) metav1.Time { return metav1.NewTime(now.Add(-d)) }

func ptr[T any](v T) *T { return &v }

func ctrl(kind, name string) []metav1.OwnerReference {
	return []metav1.OwnerReference{{Kind: kind, Name: name, Controller: ptr(true), APIVersion: "apps/v1"}}
}

// shop is a namespace with a broken web Deployment (crash-looping after a
// new image), its Service, and an OOM-killing worker.
func shop() *Snapshot {
	web := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "web-7d9-abc", Namespace: "shop", Labels: map[string]string{"app": "web"},
			OwnerReferences: ctrl("ReplicaSet", "web-7d9"), CreationTimestamp: ago(10 * time.Minute),
		},
		Spec: corev1.PodSpec{
			NodeName: "node-1", Containers: []corev1.Container{{Name: "web", Image: "shop/web:2.0"}},
			Volumes: []corev1.Volume{{Name: "cfg", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "web-config"}}}}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
			Name: "web", Image: "shop/web:2.0", RestartCount: 7,
			State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", FinishedAt: ago(time.Minute), Message: "panic: missing DATABASE_URL"}},
		}}},
	}
	worker := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "worker-0", Namespace: "shop", OwnerReferences: ctrl("StatefulSet", "worker"), CreationTimestamp: ago(time.Hour)},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "worker", Resources: corev1.ResourceRequirements{
			Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("64Mi")},
		}}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
			Name: "worker", RestartCount: 3,
			State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled", FinishedAt: ago(30 * time.Second)}},
		}}},
	}
	pull := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "api-1", Namespace: "shop", CreationTimestamp: ago(5 * time.Minute)},
		Status: corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{
			Name: "api", Image: "shop/api:nope",
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: `failed to pull "shop/api:nope": not found`}},
		}}},
	}
	pending := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "batch-1", Namespace: "shop", CreationTimestamp: ago(10 * time.Minute)},
		Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
			Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable",
			Message: "0/2 nodes are available: 2 Insufficient memory.", LastTransitionTime: ago(5 * time.Minute),
		}}},
	}
	return &Snapshot{
		Target: "dev", At: now,
		Pods: []corev1.Pod{web, worker, pull, pending},
		ReplicaSets: []appsv1.ReplicaSet{
			{
				ObjectMeta: metav1.ObjectMeta{
					Name: "web-6c5", Namespace: "shop", OwnerReferences: ctrl("Deployment", "web"),
					Annotations: map[string]string{revisionAnnotation: "1"}, CreationTimestamp: ago(48 * time.Hour),
				},
				Spec: appsv1.ReplicaSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name: "web", Image: "shop/web:1.9", Env: []corev1.EnvVar{{Name: "DATABASE_URL", Value: ScrubbedValue}},
				}}}}},
			},
			{
				ObjectMeta: metav1.ObjectMeta{
					Name: "web-7d9", Namespace: "shop", OwnerReferences: ctrl("Deployment", "web"),
					Annotations: map[string]string{revisionAnnotation: "2"}, CreationTimestamp: ago(12 * time.Minute),
				},
				Spec: appsv1.ReplicaSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name: "web", Image: "shop/web:2.0",
				}}}}},
			},
		},
		Deployments: []appsv1.Deployment{{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop", CreationTimestamp: ago(48 * time.Hour)},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr(int32(1))},
			Status: appsv1.DeploymentStatus{Conditions: []appsv1.DeploymentCondition{{
				Type: appsv1.DeploymentAvailable, Status: corev1.ConditionFalse, LastTransitionTime: ago(10 * time.Minute),
			}}},
		}},
		Services: []corev1.Service{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop", CreationTimestamp: ago(48 * time.Hour)},
				Spec:       corev1.ServiceSpec{Selector: map[string]string{"app": "web"}},
			},
			{
				ObjectMeta: metav1.ObjectMeta{Name: "typo", Namespace: "shop", CreationTimestamp: ago(48 * time.Hour)},
				Spec:       corev1.ServiceSpec{Selector: map[string]string{"app": "wbe"}},
			},
			{
				ObjectMeta: metav1.ObjectMeta{Name: "ok", Namespace: "shop", CreationTimestamp: ago(48 * time.Hour)},
				Spec:       corev1.ServiceSpec{Selector: map[string]string{"app": "ok"}},
			},
		},
		EndpointSlices: []discoveryv1.EndpointSlice{{
			ObjectMeta: metav1.ObjectMeta{Name: "ok-1", Namespace: "shop", Labels: map[string]string{"kubernetes.io/service-name": "ok"}},
			Endpoints:  []discoveryv1.Endpoint{{Addresses: []string{"10.0.0.9"}}},
		}},
		Events: []corev1.Event{{
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "shop", Name: "web-7d9-abc"},
			Reason:         "BackOff", Message: "Back-off restarting failed container web", Count: 12, Type: "Warning", LastTimestamp: ago(time.Minute),
		}},
		Custom: map[string][]unstructured.Unstructured{},
	}
}

func byRule(fs []Finding, rule string) []Finding {
	var out []Finding
	for i := range fs {
		if fs[i].Rule == rule {
			out = append(out, fs[i])
		}
	}
	return out
}

func TestDetectPodProblems(t *testing.T) {
	t.Parallel()
	fs := Detect(shop())

	crash := byRule(fs, RuleCrashLoop)
	if len(crash) != 1 || crash[0].Workload != (ObjectRef{"Deployment", "shop", "web"}) ||
		!strings.Contains(crash[0].Detail, "restarted 7 times") || !strings.Contains(crash[0].Detail, "code 1 (application error)") ||
		!strings.Contains(crash[0].Detail, "missing DATABASE_URL") || len(crash[0].Evidence) != 1 || !strings.Contains(crash[0].Evidence[0], "×12") {
		t.Fatalf("crashloop = %+v", crash)
	}
	oom := byRule(fs, RuleOOMKilled)
	if len(oom) != 1 || oom[0].Workload.Kind != "StatefulSet" || !strings.Contains(oom[0].Detail, "64Mi") {
		t.Fatalf("oom = %+v", oom)
	}
	if len(byRule(fs, RuleCrashLoop)) != 1 {
		t.Fatal("an OOM crash loop must be reported once, as OOMKilled")
	}
	pull := byRule(fs, RuleImagePull)
	if len(pull) != 1 || !strings.Contains(pull[0].Detail, "does not exist") {
		t.Fatalf("image pull = %+v", pull)
	}
	if u := byRule(fs, RuleUnschedulable); len(u) != 1 || !strings.Contains(u[0].Detail, "Insufficient memory") {
		t.Fatalf("unschedulable = %+v", u)
	}
	if fs[0].Severity != SeverityCritical || fs[len(fs)-1].Severity == SeverityCritical {
		t.Fatal("findings must be sorted by severity")
	}
}

func TestDetectWorkloadsAndServices(t *testing.T) {
	t.Parallel()
	fs := Detect(shop())
	down := byRule(fs, RuleWorkloadDown)
	if len(down) != 1 || down[0].Object.Name != "web" {
		t.Fatalf("workload down = %+v", down)
	}
	noEP := byRule(fs, RuleNoEndpoints)
	if len(noEP) != 2 {
		t.Fatalf("no-endpoints = %+v", noEP)
	}
	for _, f := range noEP {
		switch f.Object.Name {
		case "web": // attributed to the crash-looping Deployment
			if f.Workload != (ObjectRef{"Deployment", "shop", "web"}) || !strings.Contains(f.Detail, "none is ready") {
				t.Errorf("web service = %+v", f)
			}
		case "typo":
			if f.Workload.Kind != "Service" || !strings.Contains(f.Detail, "No pod matches") {
				t.Errorf("typo service = %+v", f)
			}
		default:
			t.Errorf("unexpected %+v", f)
		}
	}
}

// TestCauseOrderIsComplete keeps every rule ranked: an unranked rule sorts
// after generic symptoms such as workload-down and loses the problem title.
func TestCauseOrderIsComplete(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var rules []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, name := range vs.Names {
					if i >= len(vs.Values) {
						continue // implicitly repeated (iota) constants
					}
					if lit, ok := vs.Values[i].(*ast.BasicLit); ok && strings.HasPrefix(name.Name, "Rule") && lit.Kind == token.STRING {
						rules = append(rules, strings.Trim(lit.Value, `"`))
					}
				}
			}
		}
	}
	if len(rules) < 30 {
		t.Fatalf("found only %d rules: %v", len(rules), rules)
	}
	for _, r := range rules {
		if !slices.Contains(causeOrder, r) {
			t.Errorf("rule %q is missing from causeOrder", r)
		}
	}
	if specificity(RulePodsRejected) > specificity(RuleWorkloadDown) {
		t.Error("pods-rejected must title a problem over workload-down")
	}
}

func TestServicesEmptyByDesign(t *testing.T) {
	t.Parallel()
	s := shop()
	svc := func(name string, labels, selector map[string]string) corev1.Service {
		return corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop", Labels: labels, CreationTimestamp: ago(time.Hour)},
			Spec:       corev1.ServiceSpec{Selector: selector},
		}
	}
	replica := map[string]string{"cnpg.io/cluster": "pg", "cnpg.io/instanceRole": "replica"}
	s.Services = append(s.Services,
		// A Knative revision scaled to zero.
		svc("orders-00001-private", map[string]string{"networking.internal.knative.dev/serverlessservice": "orders-00001"},
			map[string]string{"serving.knative.dev/revisionUID": "71ca4f10"}),
		// The read-only Service of a one-instance PostgreSQL cluster.
		svc("pg-ro", nil, replica),
		// A three-instance cluster whose replicas are all down is a problem.
		svc("db-ro", nil, map[string]string{"cnpg.io/cluster": "db", "cnpg.io/instanceRole": "replica"}),
	)
	s.Pods = append(s.Pods, corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "db-2", Namespace: "shop", Labels: map[string]string{"cnpg.io/cluster": "db", "cnpg.io/instanceRole": "replica"}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	})
	var got []string
	for _, f := range byRule(Detect(s), RuleNoEndpoints) {
		got = append(got, f.Object.Name)
	}
	slices.Sort(got)
	if want := []string{"db-ro", "typo", "web"}; !slices.Equal(got, want) {
		t.Errorf("no-endpoints on %v, want %v", got, want)
	}
}

func TestDetectRejectedPods(t *testing.T) {
	t.Parallel()
	denied := `Error creating: pods "api-5f4-x" is forbidden: ValidatingAdmissionPolicy 'hangar-scc' with binding 'hangar-scc' denied request: ` +
		`unable to validate against any security context constraint: provider "restricted-v2": spec.securityContext.runAsUser: Invalid value: 0`
	failed := func(kind, name, msg string) corev1.Event {
		return corev1.Event{
			InvolvedObject: corev1.ObjectReference{Kind: kind, Namespace: "shop", Name: name}, Type: "Warning",
			Reason: "FailedCreate", Message: msg, Count: 9, FirstTimestamp: ago(20 * time.Minute), LastTimestamp: ago(time.Minute),
		}
	}
	s := shop()
	s.ReplicaSets = append(s.ReplicaSets,
		appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{Name: "api-5f4", Namespace: "shop", OwnerReferences: ctrl("Deployment", "api")},
			Spec:       appsv1.ReplicaSetSpec{Replicas: ptr(int32(2))},
		},
		// A rejection that has since cleared up: the ReplicaSet has its pods.
		appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{Name: "cache-1a2", Namespace: "shop", OwnerReferences: ctrl("Deployment", "cache")},
			Spec:       appsv1.ReplicaSetSpec{Replicas: ptr(int32(1))}, Status: appsv1.ReplicaSetStatus{Replicas: 1},
		})
	s.StatefulSets = append(s.StatefulSets, appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "shop", CreationTimestamp: ago(time.Hour)},
		Spec:       appsv1.StatefulSetSpec{Replicas: ptr(int32(1))},
	})
	s.Jobs = append(s.Jobs, batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "report-29", Namespace: "shop", OwnerReferences: []metav1.OwnerReference{{Kind: "CronJob", Name: "report", Controller: ptr(true)}}},
	})
	s.Events = append(s.Events,
		failed("ReplicaSet", "api-5f4", "(combined from similar events): "+denied),
		failed("ReplicaSet", "cache-1a2", `Error creating: pods "cache-1a2-y" is forbidden: exceeded quota: compute`),
		failed("StatefulSet", "db", `create Pod db-0 in StatefulSet db failed error: pods "db-0" is forbidden: violates PodSecurity "restricted:latest": runAsNonRoot != true`),
		failed("Job", "report-29", `Error creating: pods "report-29-z" is forbidden: exceeded quota: compute, requested: cpu=2, used: cpu=8, limited: cpu=8`))

	got := map[string]Finding{}
	for _, f := range byRule(Detect(s), RulePodsRejected) {
		got[f.Object.String()] = f
	}
	if len(got) != 3 {
		t.Fatalf("pods-rejected = %+v", got)
	}
	api := got[ObjectRef{"ReplicaSet", "shop", "api-5f4"}.String()]
	if api.Workload != (ObjectRef{"Deployment", "shop", "api"}) || api.Severity != SeverityCritical || api.Title != "Deployment shop/api cannot create pods" ||
		!strings.HasPrefix(api.Detail, "Its pods are rejected when they are created: Error creating:") || !strings.HasPrefix(api.Evidence[0], "FailedCreate: Error creating:") ||
		!strings.Contains(api.Detail, "Invalid value: 0") || !strings.Contains(api.Detail, "hangar.dev/scc-anyuid") ||
		!api.Since.Equal(ago(20*time.Minute).Time) || len(api.Evidence) != 1 {
		t.Errorf("api = %+v", api)
	}
	if db := got[ObjectRef{"StatefulSet", "shop", "db"}.String()]; db.Workload.Kind != "StatefulSet" || !strings.Contains(db.Detail, "pod-security.kubernetes.io/enforce") {
		t.Errorf("db = %+v", db)
	}
	if job := got[ObjectRef{"Job", "shop", "report-29"}.String()]; job.Workload != (ObjectRef{"CronJob", "shop", "report"}) || !strings.Contains(job.Detail, "ResourceQuota") {
		t.Errorf("job = %+v", job)
	}

	for msg, want := range map[string]string{
		`unable to validate against any security context constraint: [provider "anyuid": Forbidden]`: "oc adm policy add-scc-to-user",
		`admission webhook "validate.kyverno.svc" denied the request`:                                "",
	} {
		if got := admissionHint(msg); (want == "" && got != "") || !strings.Contains(got, want) {
			t.Errorf("admissionHint(%q) = %q, want it to mention %q", msg, got, want)
		}
	}
}

func TestDetectGraceAndHealthy(t *testing.T) {
	t.Parallel()
	s := shop()
	// Freshly scheduled trouble is not a problem yet.
	s.Pods[3].Status.Conditions[0].LastTransitionTime = ago(30 * time.Second)
	s.Services[1].CreationTimestamp = ago(30 * time.Second)
	fs := Detect(s)
	if len(byRule(fs, RuleUnschedulable)) != 0 || len(byRule(fs, RuleNoEndpoints)) != 1 {
		t.Fatalf("grace periods ignored: %+v", fs)
	}
	healthy := &Snapshot{At: now, Pods: []corev1.Pod{{
		ObjectMeta: metav1.ObjectMeta{Name: "fine", Namespace: "x"},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
			ContainerStatuses: []corev1.ContainerStatus{{Name: "c", Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}},
		},
	}}}
	if fs := Detect(healthy); len(fs) != 0 {
		t.Fatalf("healthy cluster produced %+v", fs)
	}
}

func TestDetectCustomResources(t *testing.T) {
	t.Parallel()
	s := shop()
	s.Custom["HTTPRoute"] = []unstructured.Unstructured{{Object: map[string]any{
		"metadata": map[string]any{"name": "web", "namespace": "shop"},
		"spec":     map[string]any{"rules": []any{map[string]any{"backendRefs": []any{map[string]any{"name": "web", "port": int64(80)}}}}},
		"status": map[string]any{"parents": []any{map[string]any{"conditions": []any{
			map[string]any{"type": "Accepted", "status": "True"},
			map[string]any{"type": "ResolvedRefs", "status": "False", "message": "Service shop/web has no port 8080", "lastTransitionTime": ago(time.Hour).Format(time.RFC3339)},
		}}}},
	}}}
	s.Custom["Certificate"] = []unstructured.Unstructured{{Object: map[string]any{
		"metadata": map[string]any{"name": "web-tls", "namespace": "shop"},
		"status": map[string]any{"conditions": []any{map[string]any{
			"type": "Ready", "status": "False", "reason": "Pending",
			"message": "Issuing certificate", "lastTransitionTime": ago(time.Hour).Format(time.RFC3339),
		}}},
	}}}
	s.Custom["Application"] = []unstructured.Unstructured{{Object: map[string]any{
		"metadata": map[string]any{"name": "shop", "namespace": "argocd", "creationTimestamp": ago(time.Hour).Format(time.RFC3339)},
		"status": map[string]any{
			"health": map[string]any{"status": "Degraded", "message": "Deployment web exceeded its progress deadline"},
			"sync":   map[string]any{"status": "Synced"},
		},
	}}}
	fs := Detect(s)
	if r := byRule(fs, RuleRouteUnresolved); len(r) != 1 || r[0].Workload != (ObjectRef{"Deployment", "shop", "web"}) {
		t.Fatalf("route = %+v", r)
	}
	if len(byRule(fs, RuleCertNotReady)) != 1 || len(byRule(fs, RuleArgoDegraded)) != 1 || len(byRule(fs, RuleRouteNotAccepted)) != 0 {
		t.Fatalf("custom findings = %+v", fs)
	}
}

func TestChangesExplainTheRollout(t *testing.T) {
	t.Parallel()
	s := shop()
	s.Events = append(s.Events, corev1.Event{
		Reason: "ScalingReplicaSet", Message: "Scaled up replica set web-7d9 to 1",
		InvolvedObject: corev1.ObjectReference{Kind: "Deployment", Namespace: "shop", Name: "web"}, LastTimestamp: ago(12 * time.Minute),
	})
	cs := Changes(s, now.Add(-time.Hour))
	// At equal times the rollout (the cause) comes before the scaling it did.
	if len(cs) != 2 || cs[0].Kind != ChangeRollout || cs[1].Kind != ChangeScale {
		t.Fatalf("changes = %+v", cs)
	}
	got := strings.Join(cs[0].Details, "; ")
	for _, want := range []string{"image: shop/web:1.9 → shop/web:2.0", "env vars removed DATABASE_URL"} {
		if !strings.Contains(got, want) {
			t.Errorf("rollout details %q lack %q", got, want)
		}
	}
	if strings.Contains(got, ScrubbedValue) {
		t.Error("diffs must not show environment values")
	}
	if cs := Changes(s, now.Add(-5*time.Minute)); len(cs) != 0 {
		t.Fatalf("changes before the window = %+v", cs)
	}
}

func TestNeighbors(t *testing.T) {
	t.Parallel()
	edges := Neighbors(shop(), ObjectRef{"Deployment", "shop", "web"})
	var got []string
	for _, e := range edges {
		got = append(got, e.Relation+" "+e.Object.String())
	}
	for _, want := range []string{"runs Pod shop/web-7d9-abc", "mounts ConfigMap shop/web-config", "exposed-by Service shop/web"} {
		if !slices.Contains(got, want) {
			t.Errorf("neighbors %v lack %q", got, want)
		}
	}
	pod := Neighbors(shop(), ObjectRef{"Pod", "shop", "web-7d9-abc"})
	if !slices.ContainsFunc(pod, func(e Edge) bool { return e.Relation == "owned-by" && e.Object.Name == "web" }) ||
		!slices.ContainsFunc(pod, func(e Edge) bool { return e.Relation == "scheduled-on" && e.Object.Name == "node-1" }) {
		t.Fatalf("pod neighbors = %+v", pod)
	}
}

func TestCorrelate(t *testing.T) {
	t.Parallel()
	groups := Correlate(Detect(shop()))
	var web *Group
	for i := range groups {
		if groups[i].Key == "Deployment shop/web" {
			web = &groups[i]
		}
	}
	if web == nil || len(web.Findings) != 3 || web.Severity != SeverityCritical || !strings.Contains(web.Title, "(+2 related)") {
		t.Fatalf("web group = %+v", web)
	}
}

func openStore(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "hangar.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestProblemLifecycle(t *testing.T) {
	t.Parallel()
	ps := NewProblems(openStore(t))
	ctx := t.Context()
	fs := Detect(shop())

	res, err := ps.Sync(ctx, "dev", fs, now)
	if err != nil || len(res.Opened) != len(Correlate(fs)) || len(res.Updated) != 0 {
		t.Fatalf("first scan = %+v, %v", res, err)
	}
	// Same findings: updated, not duplicated.
	res, err = ps.Sync(ctx, "dev", fs, now.Add(time.Minute))
	if err != nil || len(res.Opened) != 0 || len(res.Updated) != len(Correlate(fs)) {
		t.Fatalf("second scan = %+v, %v", res, err)
	}
	// A problem from another target is separate.
	if res, _ := ps.Sync(ctx, "prod", fs[:1], now); len(res.Opened) != 1 {
		t.Fatalf("other target = %+v", res)
	}
	// A warning that turns critical escalates; staying critical does not.
	warn := Finding{Rule: RuleAnomalyCPU, Severity: SeverityWarning, Title: "cpu", Object: ObjectRef{Kind: "Deployment", Namespace: "x", Name: "y"}}
	warn.Workload = warn.Object
	crit := warn
	crit.Rule, crit.Severity = RuleCrashLoop, SeverityCritical
	_, _ = ps.Sync(ctx, "esc", []Finding{warn}, now)
	if res, _ := ps.Sync(ctx, "esc", []Finding{warn, crit}, now.Add(time.Minute)); len(res.Escalated) != 1 || res.Escalated[0].Severity != SeverityCritical {
		t.Fatalf("escalation = %+v", res.Escalated)
	}
	if res, _ := ps.Sync(ctx, "esc", []Finding{warn, crit}, now.Add(2*time.Minute)); len(res.Escalated) != 0 {
		t.Fatalf("no new escalation = %+v", res.Escalated)
	}

	// Findings vanish: problems resolve only after the grace period.
	if res, _ := ps.Sync(ctx, "dev", nil, now.Add(time.Minute+30*time.Second)); len(res.Resolved) != 0 {
		t.Fatalf("resolved too early: %+v", res.Resolved)
	}
	res, err = ps.Sync(ctx, "dev", nil, now.Add(5*time.Minute))
	if err != nil || len(res.Resolved) != len(Correlate(fs)) {
		t.Fatalf("resolve = %+v, %v", res, err)
	}
	// Coming back soon reopens the same problem.
	web := res.Resolved[0]
	res, _ = ps.Sync(ctx, "dev", fs, now.Add(10*time.Minute))
	if !slices.ContainsFunc(res.Opened, func(p Problem) bool { return p.ID == web.ID && p.Status == StatusOpen }) {
		t.Fatalf("flapping problem not reopened: %+v", res.Opened)
	}

	list, err := ps.List(ctx, ListOptions{Target: "dev", Active: true})
	if err != nil || len(list) != len(Correlate(fs)) || list[0].Severity != SeverityCritical {
		t.Fatalf("list = %+v, %v", list, err)
	}
	for _, ref := range []string{list[0].ID, strings.ToLower(list[0].ID), ShortID(list[0].ID), list[0].ID[:20]} {
		got, err := ps.Get(ctx, ref)
		if err != nil || got.ID != list[0].ID || len(got.Findings) == 0 {
			t.Fatalf("Get(%q) = %+v, %v", ref, got.ID, err)
		}
	}
	// Problems from one scan share the ULID's timestamp prefix.
	if _, err := ps.Get(ctx, list[0].ID[:10]); err == nil || !strings.Contains(err.Error(), "several") {
		t.Fatalf("ambiguous prefix = %v", err)
	}
	if _, err := ps.Get(ctx, "ab%"); err == nil {
		t.Fatal("LIKE wildcards must be rejected")
	}
	got, _ := ps.Get(ctx, list[0].ID)
	if err := ps.SetStatus(ctx, got.ID, StatusClosed); err != nil {
		t.Fatal(err)
	}
	if got, _ := ps.Get(ctx, got.ID); got.Status != StatusClosed || got.ResolvedAt == nil {
		t.Fatalf("closed = %+v", got)
	}
	if _, err := ps.Get(ctx, "ZZZZZZ"); err == nil {
		t.Fatal("unknown ID must fail")
	}
}

func TestCollect(t *testing.T) {
	t.Parallel()
	s := shop()
	objs := []runtime.Object{
		&s.Pods[0], &s.Deployments[0], &s.ReplicaSets[0], &s.Services[0], &s.Events[0],
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-1", ManagedFields: []metav1.ManagedFieldsEntry{{Manager: "kubelet"}}}},
	}
	cs := kubefake.NewClientset(objs...)
	// Nodes are forbidden for this user: a warning, not a failure.
	cs.PrependReactor("list", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errForbidden()
	})
	route := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "gateway.networking.k8s.io/v1", "kind": "HTTPRoute",
		"metadata": map[string]any{"name": "web", "namespace": "shop"},
	}}
	listKinds := map[schema.GroupVersionResource]string{}
	for kind, gvr := range CustomResources {
		listKinds[gvr] = kind + "List"
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, route)

	c := &Collector{Target: "dev", Kube: cs, Dynamic: dyn, Now: func() time.Time { return now }}
	snap, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Pods) != 1 || len(snap.Deployments) != 1 || len(snap.Events) != 1 || len(snap.Custom["HTTPRoute"]) != 1 {
		t.Fatalf("snapshot = %d pods, %d deployments, %d events, %d routes", len(snap.Pods), len(snap.Deployments), len(snap.Events), len(snap.Custom["HTTPRoute"]))
	}
	if len(snap.Warnings) != 1 || !strings.Contains(snap.Warnings[0], "nodes") {
		t.Fatalf("warnings = %v", snap.Warnings)
	}
	if v := snap.ReplicaSets[0].Spec.Template.Spec.Containers[0].Env[0].Value; v != ScrubbedValue {
		t.Fatalf("environment values must be scrubbed, got %q", v)
	}
}

func TestCollectFailsWhenNothingIsReadable(t *testing.T) {
	t.Parallel()
	cs := kubefake.NewClientset()
	cs.PrependReactor("*", "*", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, errForbidden() })
	if _, err := (&Collector{Kube: cs}).Collect(context.Background()); err == nil {
		t.Fatal("a cluster that refuses everything must fail the scan")
	}
}

func errForbidden() error {
	return apierrors.NewForbidden(schema.GroupResource{Resource: "nodes"}, "", errors.New("RBAC: access denied"))
}

func TestCrashLoopBetweenRestarts(t *testing.T) {
	t.Parallel()
	s := shop()
	// Between restarts the container is terminated, not waiting in backoff.
	s.Pods[0].Status.ContainerStatuses[0].State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
		ExitCode: 1, Reason: "Error", FinishedAt: ago(5 * time.Second),
	}}
	fs := byRule(Detect(s), RuleCrashLoop)
	if len(fs) != 1 || !strings.Contains(fs[0].Detail, "exited with code 1") {
		t.Fatalf("crashloop = %+v", fs)
	}
	// A cause, not a consequence, titles the problem.
	for _, g := range Correlate(Detect(s)) {
		if g.Key == "Deployment shop/web" && !strings.Contains(g.Title, "crash-looping") {
			t.Fatalf("title = %q", g.Title)
		}
	}
	// A single restart is not a loop.
	s.Pods[0].Status.ContainerStatuses[0].RestartCount = 1
	if fs := byRule(Detect(s), RuleCrashLoop); len(fs) != 0 {
		t.Fatalf("one restart = %+v", fs)
	}
}
