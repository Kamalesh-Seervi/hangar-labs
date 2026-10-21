package kube

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/yaml"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/retry"
)

// FieldManager is the server-side apply field manager for everything hangar applies.
const FieldManager = "hangar"

// DecodeManifests parses multi-document YAML (or JSON) into objects. Empty
// documents are skipped and List kinds are flattened.
func DecodeManifests(data []byte) ([]*unstructured.Unstructured, error) {
	reader := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(data)))
	var out []*unstructured.Unstructured
	for doc := 1; ; doc++ {
		raw, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, errdefs.Newf(errdefs.KindInvalidArgument, "manifest document %d: %w", doc, err)
		}
		js, err := yaml.YAMLToJSON(raw)
		if err != nil {
			return nil, errdefs.Newf(errdefs.KindInvalidArgument, "manifest document %d: %w", doc, err)
		}
		if t := bytes.TrimSpace(js); len(t) == 0 || string(t) == "null" || string(t) == "{}" {
			continue
		}
		obj, _, err := unstructured.UnstructuredJSONScheme.Decode(js, nil, nil)
		if err != nil {
			return nil, errdefs.Newf(errdefs.KindInvalidArgument, "manifest document %d: %w", doc, err)
		}
		switch o := obj.(type) {
		case *unstructured.UnstructuredList:
			for i := range o.Items {
				if err := checkObject(&o.Items[i], doc); err != nil {
					return nil, err
				}
				out = append(out, &o.Items[i])
			}
		case *unstructured.Unstructured:
			if err := checkObject(o, doc); err != nil {
				return nil, err
			}
			out = append(out, o)
		default:
			return nil, errdefs.Newf(errdefs.KindInvalidArgument, "manifest document %d: unsupported object %T", doc, obj)
		}
	}
}

func checkObject(u *unstructured.Unstructured, doc int) error {
	if u.GetName() == "" {
		return errdefs.Newf(errdefs.KindInvalidArgument, "manifest document %d: %s has no metadata.name (generateName cannot be applied)", doc, u.GetKind())
	}
	return nil
}

// Describe renders an object reference such as "Deployment argocd/argocd-server".
func Describe(u *unstructured.Unstructured) string {
	if ns := u.GetNamespace(); ns != "" {
		return u.GetKind() + " " + ns + "/" + u.GetName()
	}
	return u.GetKind() + " " + u.GetName()
}

// installOrder follows Helm's install order: dependencies (namespaces, CRDs,
// RBAC, config) before the workloads that use them.
var installOrder = []string{
	"PriorityClass", "Namespace", "NetworkPolicy", "ResourceQuota", "LimitRange", "PodDisruptionBudget",
	"ServiceAccount", "Secret", "ConfigMap", "StorageClass", "PersistentVolume", "PersistentVolumeClaim",
	"CustomResourceDefinition", "ClusterRole", "ClusterRoleBinding", "Role", "RoleBinding", "Service",
	"DaemonSet", "Pod", "ReplicationController", "ReplicaSet", "Deployment", "HorizontalPodAutoscaler",
	"StatefulSet", "Job", "CronJob", "IngressClass", "Ingress", "APIService",
}

func kindRank(kind string) int {
	if i := slices.Index(installOrder, kind); i >= 0 {
		return i
	}
	switch kind {
	case "MutatingWebhookConfiguration", "ValidatingWebhookConfiguration", "ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding",
		"MutatingAdmissionPolicy", "MutatingAdmissionPolicyBinding":
		// Last: admission hooks can reject later objects until their backends run.
		return len(installOrder) + 1
	default:
		return len(installOrder) // custom resources
	}
}

// SortForApply returns objs in install order (stable). Deletion uses the reverse.
func SortForApply(objs []*unstructured.Unstructured) []*unstructured.Unstructured {
	out := slices.Clone(objs)
	slices.SortStableFunc(out, func(a, b *unstructured.Unstructured) int {
		return kindRank(a.GetKind()) - kindRank(b.GetKind())
	})
	return out
}

func isCRD(u *unstructured.Unstructured) bool {
	return u.GetKind() == "CustomResourceDefinition" && u.GroupVersionKind().Group == "apiextensions.k8s.io"
}

// Applier applies objects with server-side apply.
type Applier struct {
	Dynamic      dynamic.Interface
	Mapper       meta.RESTMapper
	FieldManager string
	// RetryPolicy governs retries of transient API errors (default: 5 attempts).
	RetryPolicy *retry.Policy
	// EstablishTimeout bounds waiting for new CRDs (default 60s).
	EstablishTimeout time.Duration
}

// ApplyOptions configures Apply.
type ApplyOptions struct {
	// DefaultNamespace is used for namespaced objects without a namespace.
	DefaultNamespace string
	DryRun           bool
	// Force takes ownership of fields managed by others (e.g. a kubectl edit).
	Force bool
}

// Apply applies objs in install order. New CRDs are waited on (Established)
// before custom resources that may depend on them. It stops at the first error.
func (a *Applier) Apply(ctx context.Context, objs []*unstructured.Unstructured, o ApplyOptions) ([]*unstructured.Unstructured, error) {
	sorted := SortForApply(objs)
	results := make([]*unstructured.Unstructured, 0, len(sorted))
	var pendingCRDs []*unstructured.Unstructured
	for _, obj := range sorted {
		if len(pendingCRDs) > 0 && !isCRD(obj) && kindRank(obj.GetKind()) > kindRank("CustomResourceDefinition") && !o.DryRun {
			if err := a.waitEstablished(ctx, pendingCRDs); err != nil {
				return results, err
			}
			pendingCRDs = nil
		}
		res, err := a.applyOne(ctx, obj, o)
		if err != nil {
			return results, err
		}
		results = append(results, res)
		if isCRD(obj) {
			pendingCRDs = append(pendingCRDs, obj)
		}
	}
	if len(pendingCRDs) > 0 && !o.DryRun {
		if err := a.waitEstablished(ctx, pendingCRDs); err != nil {
			return results, err
		}
	}
	return results, nil
}

func (a *Applier) waitEstablished(ctx context.Context, crds []*unstructured.Unstructured) error {
	timeout := a.EstablishTimeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	wctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := a.WaitReady(wctx, crds, WaitOptions{Interval: 500 * time.Millisecond}); err != nil {
		return fmt.Errorf("waiting for CustomResourceDefinitions: %w", err)
	}
	if r, ok := a.Mapper.(meta.ResettableRESTMapper); ok {
		r.Reset()
	}
	return nil
}

func (a *Applier) resource(obj *unstructured.Unstructured, defaultNS string) (dynamic.ResourceInterface, *unstructured.Unstructured, error) {
	gvk := obj.GroupVersionKind()
	mapping, err := a.mapping(gvk)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", Describe(obj), err)
	}
	if mapping.Scope.Name() == meta.RESTScopeNameNamespace {
		ns := obj.GetNamespace()
		if ns == "" {
			ns = defaultNS
		}
		if ns == "" {
			return nil, nil, errdefs.Newf(errdefs.KindInvalidArgument, "%s is namespaced but has no namespace", Describe(obj))
		}
		if ns != obj.GetNamespace() {
			obj = obj.DeepCopy()
			obj.SetNamespace(ns)
		}
		return a.Dynamic.Resource(mapping.Resource).Namespace(ns), obj, nil
	}
	if obj.GetNamespace() != "" {
		obj = obj.DeepCopy()
		obj.SetNamespace("")
	}
	return a.Dynamic.Resource(mapping.Resource), obj, nil
}

func (a *Applier) mapping(gvk schema.GroupVersionKind) (*meta.RESTMapping, error) {
	m, err := a.Mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if meta.IsNoMatchError(err) {
		if r, ok := a.Mapper.(meta.ResettableRESTMapper); ok {
			r.Reset() // discovery may predate a CRD installed since
			m, err = a.Mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		}
	}
	if err != nil {
		return nil, Classify(err)
	}
	return m, nil
}

func (a *Applier) retryPolicy() retry.Policy {
	if a.RetryPolicy != nil {
		return *a.RetryPolicy
	}
	return retry.Policy{Initial: 500 * time.Millisecond, Max: 5 * time.Second, MaxAttempts: 5}
}

func (a *Applier) applyOne(ctx context.Context, obj *unstructured.Unstructured, o ApplyOptions) (*unstructured.Unstructured, error) {
	ri, obj, err := a.resource(obj, o.DefaultNamespace)
	if err != nil {
		return nil, err
	}
	opts := metav1.ApplyOptions{FieldManager: a.FieldManager, Force: o.Force}
	if opts.FieldManager == "" {
		opts.FieldManager = FieldManager
	}
	if o.DryRun {
		opts.DryRun = []string{metav1.DryRunAll}
	}
	var res *unstructured.Unstructured
	err = retry.Do(ctx, a.retryPolicy(), func(ctx context.Context) error {
		var err error
		res, err = ri.Apply(ctx, obj.GetName(), obj, opts)
		return Classify(err)
	})
	if err != nil {
		return nil, fmt.Errorf("applying %s: %w", Describe(obj), err)
	}
	return res, nil
}

// DeleteOptions configures Delete.
type DeleteOptions struct {
	DefaultNamespace string
}

// Delete removes objs in reverse install order. Missing objects and object
// kinds whose CRD is already gone are ignored.
func (a *Applier) Delete(ctx context.Context, objs []*unstructured.Unstructured, o DeleteOptions) error {
	sorted := SortForApply(objs)
	slices.Reverse(sorted)
	policy := metav1.DeletePropagationBackground
	var errs []error
	for _, obj := range sorted {
		ri, obj, err := a.resource(obj, o.DefaultNamespace)
		if err != nil {
			if meta.IsNoMatchError(errors.Unwrap(err)) || errdefs.Is(err, errdefs.KindFailedPrecondition) {
				continue
			}
			errs = append(errs, err)
			continue
		}
		err = retry.Do(ctx, a.retryPolicy(), func(ctx context.Context) error {
			return Classify(ri.Delete(ctx, obj.GetName(), metav1.DeleteOptions{PropagationPolicy: &policy}))
		})
		if err != nil && !errdefs.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("deleting %s: %w", Describe(obj), err))
		}
	}
	return errors.Join(errs...)
}

// Get fetches the live state of obj.
func (a *Applier) Get(ctx context.Context, obj *unstructured.Unstructured, defaultNS string) (*unstructured.Unstructured, error) {
	ri, obj, err := a.resource(obj, defaultNS)
	if err != nil {
		return nil, err
	}
	live, err := ri.Get(ctx, obj.GetName(), metav1.GetOptions{})
	return live, Classify(err)
}

// ToUnstructured converts a typed object (with TypeMeta set) to unstructured.
func ToUnstructured(obj runtime.Object) (*unstructured.Unstructured, error) {
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		return nil, err
	}
	u := &unstructured.Unstructured{Object: m}
	if u.GetKind() == "" || u.GetAPIVersion() == "" {
		return nil, errors.New("object has no apiVersion/kind set")
	}
	return u, nil
}

// Strip removes server-populated fields so an object can be shown as a manifest.
func Strip(u *unstructured.Unstructured) *unstructured.Unstructured {
	c := u.DeepCopy()
	c.SetManagedFields(nil)
	c.SetResourceVersion("")
	c.SetUID("")
	c.SetGeneration(0)
	c.SetCreationTimestamp(metav1.Time{})
	unstructured.RemoveNestedField(c.Object, "status")
	if ann := c.GetAnnotations(); ann != nil {
		delete(ann, "kubectl.kubernetes.io/last-applied-configuration")
		if len(ann) == 0 {
			ann = nil
		}
		c.SetAnnotations(ann)
	}
	return c
}

// isBuiltinGroup reports API groups served by Kubernetes itself.
func isBuiltinGroup(group string) bool {
	return group == "" || !strings.Contains(group, ".") || strings.HasSuffix(group, ".k8s.io")
}
