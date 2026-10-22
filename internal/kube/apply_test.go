package kube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/retry"
)

// fakeCluster is a minimal in-memory API server built from fake-client reactors.
type fakeCluster struct {
	mu       sync.Mutex
	objs     map[string]*unstructured.Unstructured
	applied  []string
	options  []k8stesting.PatchActionImpl
	deleted  []string
	failures map[string]int // key -> remaining 503 responses
	gets     int
	client   *dynamicfake.FakeDynamicClient
}

func newFakeCluster() *fakeCluster {
	c := &fakeCluster{objs: map[string]*unstructured.Unstructured{}, failures: map[string]int{}}
	c.client = dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	c.client.PrependReactor("patch", "*", c.patch)
	c.client.PrependReactor("get", "*", c.get)
	c.client.PrependReactor("delete", "*", c.del)
	return c
}

func key(resource, ns, name string) string { return resource + "/" + ns + "/" + name }

func (c *fakeCluster) patch(action k8stesting.Action) (bool, runtime.Object, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	pa := action.(k8stesting.PatchActionImpl)
	k := key(pa.GetResource().Resource, pa.GetNamespace(), pa.Name)
	if c.failures[k] > 0 {
		c.failures[k]--
		return true, nil, apierrors.NewServiceUnavailable("etcd leader changed")
	}
	obj := &unstructured.Unstructured{}
	if err := json.Unmarshal(pa.Patch, &obj.Object); err != nil {
		return true, nil, err
	}
	if obj.GetKind() == "CustomResourceDefinition" {
		_ = unstructured.SetNestedSlice(obj.Object, []any{
			map[string]any{"type": "NamesAccepted", "status": "True"},
			map[string]any{"type": "Established", "status": "True"},
		}, "status", "conditions")
	}
	c.objs[k] = obj
	c.applied = append(c.applied, obj.GetKind()+"/"+obj.GetName())
	c.options = append(c.options, pa)
	return true, obj.DeepCopy(), nil
}

func (c *fakeCluster) get(action k8stesting.Action) (bool, runtime.Object, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gets++
	ga := action.(k8stesting.GetActionImpl)
	if obj, ok := c.objs[key(ga.GetResource().Resource, ga.GetNamespace(), ga.Name)]; ok {
		return true, obj.DeepCopy(), nil
	}
	return true, nil, apierrors.NewNotFound(ga.GetResource().GroupResource(), ga.Name)
}

func (c *fakeCluster) del(action k8stesting.Action) (bool, runtime.Object, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	da := action.(k8stesting.DeleteActionImpl)
	k := key(da.GetResource().Resource, da.GetNamespace(), da.Name)
	if _, ok := c.objs[k]; !ok {
		return true, nil, apierrors.NewNotFound(da.GetResource().GroupResource(), da.Name)
	}
	delete(c.objs, k)
	c.deleted = append(c.deleted, da.Name)
	return true, nil, nil
}

func (c *fakeCluster) put(resource string, obj *unstructured.Unstructured) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.objs[key(resource, obj.GetNamespace(), obj.GetName())] = obj
}

var widgetGVK = schema.GroupVersionKind{Group: "example.com", Version: "v1", Kind: "Widget"}

type resettableMapper struct {
	*meta.DefaultRESTMapper
	resets  int
	onReset func(*meta.DefaultRESTMapper)
}

func (m *resettableMapper) Reset() {
	m.resets++
	if m.onReset != nil {
		m.onReset(m.DefaultRESTMapper)
	}
}

// newMapper knows core kinds; Widget becomes known only after a Reset (as
// with discovery after its CRD is established).
func newMapper() *resettableMapper {
	m := meta.NewDefaultRESTMapper(nil)
	m.Add(schema.GroupVersionKind{Version: "v1", Kind: "Namespace"}, meta.RESTScopeRoot)
	m.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	m.Add(schema.GroupVersionKind{Version: "v1", Kind: "Service"}, meta.RESTScopeNamespace)
	m.Add(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}, meta.RESTScopeNamespace)
	m.Add(schema.GroupVersionKind{Group: "batch", Version: "v1", Kind: "Job"}, meta.RESTScopeNamespace)
	m.Add(schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRole"}, meta.RESTScopeRoot)
	m.Add(schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"}, meta.RESTScopeRoot)
	return &resettableMapper{DefaultRESTMapper: m, onReset: func(m *meta.DefaultRESTMapper) {
		m.Add(widgetGVK, meta.RESTScopeNamespace)
	}}
}

func newTestApplier(c *fakeCluster, m meta.RESTMapper) *Applier {
	return &Applier{
		Dynamic: c.client, Mapper: m, FieldManager: FieldManager,
		RetryPolicy: &retry.Policy{Initial: time.Millisecond, Max: time.Millisecond, MaxAttempts: 5},
	}
}

const bundle = `
# A widget controller with its CRD, deliberately out of order.
apiVersion: example.com/v1
kind: Widget
metadata: {name: sprocket, namespace: demo}
spec: {size: 3}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: widget-controller}
spec: {replicas: 1}
---
---
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: widgets.example.com}
spec: {group: example.com}
---
apiVersion: v1
kind: List
items:
- {apiVersion: v1, kind: Namespace, metadata: {name: demo}}
- {apiVersion: rbac.authorization.k8s.io/v1, kind: ClusterRole, metadata: {name: widget-reader, namespace: ignored}}
---
{"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "widget-config"}, "data": {"replicas": "2"}}
`

func TestDecodeManifests(t *testing.T) {
	t.Parallel()
	objs, err := DecodeManifests([]byte(bundle))
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, o := range objs {
		kinds = append(kinds, o.GetKind())
	}
	want := []string{"Widget", "Deployment", "CustomResourceDefinition", "Namespace", "ClusterRole", "ConfigMap"}
	if !slices.Equal(kinds, want) {
		t.Fatalf("kinds = %v", kinds)
	}
	if replicas, _, _ := unstructured.NestedInt64(objs[1].Object, "spec", "replicas"); replicas != 1 {
		t.Fatal("integers must decode as int64")
	}
	for _, bad := range []string{
		"apiVersion: v1\nkind: ConfigMap\nmetadata: {generateName: x-}\n",
		"metadata: {name: x}\n",
		"apiVersion: v1\nkind: ConfigMap\nmetadata: {name: [unclosed\n",
	} {
		if _, err := DecodeManifests([]byte(bad)); !errdefs.Is(err, errdefs.KindInvalidArgument) {
			t.Errorf("DecodeManifests(%q) err = %v", bad, err)
		}
	}
	if objs, err := DecodeManifests([]byte("---\n# only comments\n---\n")); err != nil || len(objs) != 0 {
		t.Fatalf("empty input = %v, %v", objs, err)
	}
}

func TestApplyOrdersWaitsForCRDsAndUsesSSA(t *testing.T) {
	t.Parallel()
	c := newFakeCluster()
	m := newMapper()
	objs, err := DecodeManifests([]byte(bundle))
	if err != nil {
		t.Fatal(err)
	}
	res, err := newTestApplier(c, m).Apply(t.Context(), objs, ApplyOptions{DefaultNamespace: "widgets", Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != len(objs) {
		t.Fatalf("results = %d", len(res))
	}
	want := []string{
		"Namespace/demo", "ConfigMap/widget-config", "CustomResourceDefinition/widgets.example.com",
		"ClusterRole/widget-reader", "Deployment/widget-controller", "Widget/sprocket",
	}
	if !slices.Equal(c.applied, want) {
		t.Fatalf("apply order = %v", c.applied)
	}
	if m.resets == 0 {
		t.Fatal("the REST mapper must be reset once new CRDs are established")
	}
	for _, pa := range c.options {
		if pa.PatchType != types.ApplyPatchType || pa.PatchOptions.FieldManager != FieldManager || pa.PatchOptions.Force == nil || !*pa.PatchOptions.Force {
			t.Fatalf("patch = %s %+v", pa.PatchType, pa.PatchOptions)
		}
	}
	if _, ok := c.objs[key("deployments", "widgets", "widget-controller")]; !ok {
		t.Fatal("namespaced objects without a namespace must use the default namespace")
	}
	if cr := c.objs[key("clusterroles", "", "widget-reader")]; cr == nil || cr.GetNamespace() != "" {
		t.Fatal("cluster-scoped objects must not carry a namespace")
	}
}

func TestApplyDryRun(t *testing.T) {
	t.Parallel()
	c := newFakeCluster()
	objs, _ := DecodeManifests([]byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a, namespace: x}\n"))
	if _, err := newTestApplier(c, newMapper()).Apply(t.Context(), objs, ApplyOptions{DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if got := c.options[0].PatchOptions.DryRun; !slices.Equal(got, []string{"All"}) {
		t.Fatalf("dryRun = %v", got)
	}
}

func TestApplyRetriesTransientErrors(t *testing.T) {
	t.Parallel()
	c := newFakeCluster()
	c.failures[key("configmaps", "x", "a")] = 2
	objs, _ := DecodeManifests([]byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a, namespace: x}\n"))
	if _, err := newTestApplier(c, newMapper()).Apply(t.Context(), objs, ApplyOptions{}); err != nil {
		t.Fatalf("transient errors must be retried: %v", err)
	}
	c.failures[key("configmaps", "x", "a")] = 10
	_, err := newTestApplier(c, newMapper()).Apply(t.Context(), objs, ApplyOptions{})
	if !errdefs.Is(err, errdefs.KindUnavailable) || !strings.Contains(err.Error(), "ConfigMap x/a") {
		t.Fatalf("persistent outage err = %v", err)
	}
}

func TestApplyErrors(t *testing.T) {
	t.Parallel()
	c := newFakeCluster()
	a := newTestApplier(c, newMapper())
	noNS, _ := DecodeManifests([]byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n"))
	if _, err := a.Apply(t.Context(), noNS, ApplyOptions{}); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("missing namespace err = %v", err)
	}
	unknown, _ := DecodeManifests([]byte("apiVersion: nope.io/v1\nkind: Gadget\nmetadata: {name: g, namespace: x}\n"))
	if _, err := a.Apply(t.Context(), unknown, ApplyOptions{}); !errdefs.Is(err, errdefs.KindFailedPrecondition) || len(errdefs.Hints(err)) == 0 {
		t.Fatalf("unknown kind err = %v", err)
	}
}

func deployment(ready bool) *unstructured.Unstructured {
	readyReplicas := int64(0)
	if ready {
		readyReplicas = 2
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{"name": "web", "namespace": "shop", "generation": int64(1)},
		"spec":     map[string]any{"replicas": int64(2)},
		"status": map[string]any{
			"observedGeneration": int64(1), "replicas": int64(2), "updatedReplicas": int64(2),
			"readyReplicas": readyReplicas, "availableReplicas": readyReplicas,
			"conditions": []any{
				map[string]any{"type": "Available", "status": map[bool]string{true: "True", false: "False"}[ready], "reason": "MinimumReplicasAvailable"},
				map[string]any{"type": "Progressing", "status": "True", "reason": "NewReplicaSetAvailable"},
			},
		},
	}}
}

func TestWaitReady(t *testing.T) {
	t.Parallel()
	ref := func(kind, apiVersion, ns, name string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		u.SetAPIVersion(apiVersion)
		u.SetKind(kind)
		u.SetNamespace(ns)
		u.SetName(name)
		return u
	}
	dep := ref("Deployment", "apps/v1", "shop", "web")
	cm := ref("ConfigMap", "v1", "shop", "cfg")

	c := newFakeCluster()
	c.put("deployments", deployment(true))
	a := newTestApplier(c, newMapper())
	if err := a.WaitReady(t.Context(), []*unstructured.Unstructured{dep, cm}, WaitOptions{Interval: time.Millisecond}); err != nil {
		t.Fatalf("ready deployment: %v", err)
	}
	if c.gets != 1 {
		t.Fatalf("status-less kinds must not be polled (gets = %d)", c.gets)
	}

	slow := newFakeCluster()
	slow.put("deployments", deployment(false))
	var progress int
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	err := newTestApplier(slow, newMapper()).WaitReady(ctx, []*unstructured.Unstructured{dep, ref("Job", "batch/v1", "shop", "migrate")},
		WaitOptions{Interval: 5 * time.Millisecond, OnProgress: func(p []ObjectStatus) { progress = len(p) }})
	if !errdefs.Is(err, errdefs.KindDeadlineExceeded) || !strings.Contains(err.Error(), "Deployment shop/web") ||
		!strings.Contains(err.Error(), "Job shop/migrate: not found yet") || len(errdefs.Hints(err)) == 0 {
		t.Fatalf("timeout err = %v", err)
	}
	if progress != 2 {
		t.Fatalf("progress callback saw %d pending objects", progress)
	}

	// Running out of time during a poll is reported as a timeout listing what
	// is pending, whether the request saw the deadline before the context did
	// (client-go's rate limiter refuses to wait past it) or after.
	limiterErr := errors.New("client rate limiter Wait returned an error: rate: Wait(n=1) would exceed context deadline")
	for name, block := range map[string]bool{"before the deadline": false, "at the deadline": true} {
		limited := newFakeCluster()
		limited.put("deployments", deployment(false))
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		var gets atomic.Int32
		limited.client.PrependReactor("get", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
			if gets.Add(1) != 2 {
				return false, nil, nil // answered by the fake cluster
			}
			if block {
				<-ctx.Done()
			}
			return true, nil, limiterErr
		})
		err := newTestApplier(limited, newMapper()).WaitReady(ctx, []*unstructured.Unstructured{dep}, WaitOptions{Interval: time.Millisecond})
		cancel()
		if !errdefs.Is(err, errdefs.KindDeadlineExceeded) || !strings.Contains(err.Error(), "timed out waiting") ||
			!strings.Contains(err.Error(), "Deployment shop/web") || strings.Contains(err.Error(), "rate limiter") {
			t.Errorf("rate limiter error %s = %v", name, err)
		}
	}

	failed := newFakeCluster()
	job := ref("Job", "batch/v1", "shop", "migrate")
	_ = unstructured.SetNestedSlice(job.Object, []any{map[string]any{
		"type": "Failed", "status": "True", "reason": "BackoffLimitExceeded", "message": "Job has reached the specified backoff limit",
	}}, "status", "conditions")
	failed.put("jobs", job)
	err = newTestApplier(failed, newMapper()).WaitReady(t.Context(), []*unstructured.Unstructured{ref("Job", "batch/v1", "shop", "migrate")}, WaitOptions{Interval: time.Hour})
	if !errdefs.Is(err, errdefs.KindFailedPrecondition) || !strings.Contains(err.Error(), "failed") {
		t.Fatalf("failed job err = %v", err)
	}
}

func TestDeleteReverseOrderIgnoresMissing(t *testing.T) {
	t.Parallel()
	c := newFakeCluster()
	objs, _ := DecodeManifests([]byte(`
apiVersion: v1
kind: Namespace
metadata: {name: demo}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: web, namespace: demo}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: gone, namespace: demo}
---
apiVersion: nope.io/v1
kind: Gadget
metadata: {name: orphan, namespace: demo}
`))
	a := newTestApplier(c, newMapper())
	if _, err := a.Apply(t.Context(), objs[:2], ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := a.Delete(t.Context(), objs, DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.deleted, []string{"web", "demo"}) {
		t.Fatalf("deleted = %v", c.deleted)
	}
}

func TestClassify(t *testing.T) {
	t.Parallel()
	gr := schema.GroupResource{Resource: "pods"}
	cases := []struct {
		err  error
		kind errdefs.Kind
	}{
		{apierrors.NewNotFound(gr, "x"), errdefs.KindNotFound},
		{apierrors.NewAlreadyExists(gr, "x"), errdefs.KindAlreadyExists},
		{apierrors.NewConflict(gr, "x", errors.New("changed")), errdefs.KindConflict},
		{apierrors.NewBadRequest("bad"), errdefs.KindInvalidArgument},
		{apierrors.NewForbidden(gr, "x", errors.New("rbac")), errdefs.KindPermissionDenied},
		{apierrors.NewUnauthorized("expired"), errdefs.KindUnauthenticated},
		{apierrors.NewServiceUnavailable("busy"), errdefs.KindUnavailable},
		{apierrors.NewTooManyRequests("slow down", 1), errdefs.KindUnavailable},
		{apierrors.NewInternalError(errors.New("etcd")), errdefs.KindUnavailable},
		{&meta.NoKindMatchError{GroupKind: schema.GroupKind{Kind: "Widget"}}, errdefs.KindFailedPrecondition},
		{&net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}, errdefs.KindUnavailable},
		{fmt.Errorf("client rate limiter Wait returned an error: %w", errors.New("rate: Wait(n=1) would exceed context deadline")), errdefs.KindDeadlineExceeded},
		{errors.New("plain"), errdefs.KindUnknown},
	}
	for _, c := range cases {
		if got := errdefs.KindOf(Classify(c.err)); got != c.kind {
			t.Errorf("Classify(%v) = %v, want %v", c.err, got, c.kind)
		}
	}
	if Classify(nil) != nil {
		t.Error("Classify(nil) must be nil")
	}
}

func TestStripHelpers(t *testing.T) {
	t.Parallel()
	d := deployment(true)
	d.SetManagedFields(nil)
	d.SetAnnotations(map[string]string{lastAppliedAnnotation: strings.Repeat("x", 1000), "team": "payments"})
	d.SetResourceVersion("42")
	out := Strip(d)
	if _, ok := out.Object["status"]; ok || out.GetResourceVersion() != "" || len(out.GetAnnotations()) != 1 {
		t.Fatalf("Strip = %v", out.Object)
	}
	if d.GetResourceVersion() != "42" {
		t.Fatal("Strip must not modify its input")
	}
	cached, err := StripForCache(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cached.(*unstructured.Unstructured).GetAnnotations()[lastAppliedAnnotation]; ok {
		t.Fatal("StripForCache must drop the last-applied annotation")
	}
	if v, err := StripForCache("tombstone"); err != nil || v != "tombstone" {
		t.Fatal("non-objects must pass through")
	}
}

func TestNeedsWait(t *testing.T) {
	t.Parallel()
	yes := []schema.GroupVersionKind{
		{Group: "apps", Version: "v1", Kind: "Deployment"},
		{Group: "batch", Version: "v1", Kind: "Job"},
		{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"},
		widgetGVK,
		{Group: "cert-manager.io", Version: "v1", Kind: "Certificate"},
	}
	no := []schema.GroupVersionKind{
		{Version: "v1", Kind: "ConfigMap"},
		{Version: "v1", Kind: "Service"},
		{Version: "v1", Kind: "PersistentVolumeClaim"},
		{Group: "batch", Version: "v1", Kind: "CronJob"},
		{Group: "gateway.networking.k8s.io", Version: "v1", Kind: "HTTPRoute"},
		{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "Role"},
	}
	for _, g := range yes {
		if !NeedsWait(g) {
			t.Errorf("NeedsWait(%v) = false", g)
		}
	}
	for _, g := range no {
		if NeedsWait(g) {
			t.Errorf("NeedsWait(%v) = true", g)
		}
	}
}

func TestConditionReadiness(t *testing.T) {
	t.Parallel()
	provider := func(conds ...map[string]any) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		u.SetAPIVersion("pkg.crossplane.io/v1")
		u.SetKind("Provider")
		u.SetName("provider-kubernetes")
		list := make([]any, len(conds))
		for i, c := range conds {
			list[i] = c
		}
		_ = unstructured.SetNestedSlice(u.Object, list, "status", "conditions")
		return u
	}
	want, ok := readyConditions[provider().GroupVersionKind().GroupKind()]
	if !ok {
		t.Fatal("Crossplane providers need a readiness rule")
	}
	st := conditionStatus("Provider provider-kubernetes", provider(
		map[string]any{"type": "Installed", "status": "True"},
		map[string]any{"type": "Healthy", "status": "False", "reason": "UnhealthyPackageRevision", "message": "pulling"},
	), want)
	if st.Status != "InProgress" || st.Message != "Healthy: UnhealthyPackageRevision pulling" {
		t.Fatalf("unhealthy = %+v", st)
	}
	if st := conditionStatus("p", provider(), want); st.Status != "InProgress" || st.Message != "Installed is not True yet" {
		t.Fatalf("fresh = %+v", st)
	}
	st = conditionStatus("p", provider(
		map[string]any{"type": "Installed", "status": "True"},
		map[string]any{"type": "Healthy", "status": "True"},
	), want)
	if st.Status != "Current" {
		t.Fatalf("healthy = %+v", st)
	}
}

func TestSortForApply(t *testing.T) {
	t.Parallel()
	var objs []*unstructured.Unstructured
	for _, kind := range []string{
		"ValidatingAdmissionPolicy", "MutatingAdmissionPolicyBinding", "Pipeline", "Deployment",
		"MutatingAdmissionPolicy", "CustomResourceDefinition", "Namespace", "MutatingWebhookConfiguration",
	} {
		u := &unstructured.Unstructured{}
		u.SetKind(kind)
		objs = append(objs, u)
	}
	var got []string
	for _, u := range SortForApply(objs) {
		got = append(got, u.GetKind())
	}
	// Admission hooks go last, in their original order, so they cannot reject
	// or change objects of the same apply before their backends run.
	want := []string{
		"Namespace", "CustomResourceDefinition", "Deployment", "Pipeline",
		"ValidatingAdmissionPolicy", "MutatingAdmissionPolicyBinding", "MutatingAdmissionPolicy", "MutatingWebhookConfiguration",
	}
	if !slices.Equal(got, want) {
		t.Errorf("order = %v\nwant    %v", got, want)
	}
}
