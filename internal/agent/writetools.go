package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pmezard/go-difflib/difflib"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/yaml"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/aiops"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/kube"
)

const fieldManager = "hangar-agent"

func writeTools() []*Tool {
	return []*Tool{
		{
			Name:        "rollout_restart",
			Description: "Restart all pods of a Deployment, StatefulSet or DaemonSet with a rolling restart.",
			Parameters: object([]string{"kind", "namespace", "name"}, map[string]any{
				"kind":      map[string]any{"type": "string", "enum": []string{"Deployment", "StatefulSet", "DaemonSet"}},
				"namespace": strProp("Namespace"), "name": strProp("Name"),
			}),
			Write: true, Plan: planRestart, Apply: applyRestart,
		},
		{
			Name:        "scale",
			Description: "Change the replica count of a Deployment or StatefulSet.",
			Parameters: object([]string{"kind", "namespace", "name", "replicas"}, map[string]any{
				"kind":      map[string]any{"type": "string", "enum": []string{"Deployment", "StatefulSet"}},
				"namespace": strProp("Namespace"), "name": strProp("Name"),
				"replicas": map[string]any{"type": "integer", "minimum": 0, "maximum": 50},
			}),
			Write: true, Plan: planScale, Apply: applyScale,
		},
		{
			Name:        "rollout_undo",
			Description: "Roll a Deployment back to an earlier revision (the previous one by default), like 'kubectl rollout undo'.",
			Parameters: object([]string{"namespace", "name"}, map[string]any{
				"namespace": strProp("Namespace"), "name": strProp("Deployment name"),
				"to_revision": intProp("Revision to restore (default: the previous one)"),
			}),
			Write: true, Plan: planUndo, Apply: applyUndo,
		},
		{
			Name:        "delete_pod",
			Description: "Delete a pod so its controller recreates it (refused for pods without a controller).",
			Parameters: object([]string{"namespace", "name"}, map[string]any{
				"namespace": strProp("Namespace"), "name": strProp("Pod name"),
			}),
			Write: true, Plan: planDeletePod, Apply: applyDeletePod,
		},
		{
			Name: "patch",
			Description: "Apply a JSON merge patch to any namespaced object, e.g. to fix an image, a probe or resources. " +
				"The change is validated with a server-side dry run first.",
			Parameters: object([]string{"kind", "namespace", "name", "patch"}, map[string]any{
				"kind": strProp("Kind or resource"), "namespace": strProp("Namespace"), "name": strProp("Name"),
				"patch": map[string]any{"type": "object", "description": "JSON merge patch, e.g. {\"spec\":{\"replicas\":2}}"},
			}),
			Write: true, Plan: planPatch, Apply: applyPatch,
		},
	}
}

type workloadArgs struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Replicas  *int32 `json:"replicas"`
}

func appsGVR(resource string) schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: resource}
}

func workloadGVR(kind string) (string, error) {
	switch strings.ToLower(kind) {
	case "deployment":
		return "deployments", nil
	case "statefulset":
		return "statefulsets", nil
	case "daemonset":
		return "daemonsets", nil
	}
	return "", errdefs.Newf(errdefs.KindInvalidArgument, "kind must be Deployment, StatefulSet or DaemonSet, not %q", kind)
}

func planRestart(ctx context.Context, env *Env, args json.RawMessage) (*Proposal, error) {
	var a workloadArgs
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	res, err := workloadGVR(a.Kind)
	if err != nil {
		return nil, err
	}
	if _, err := getWorkload(ctx, env, res, a.Namespace, a.Name); err != nil {
		return nil, err
	}
	return &Proposal{
		Summary:  fmt.Sprintf("Rolling restart of %s %s/%s", a.Kind, a.Namespace, a.Name),
		Diff:     "+ spec.template.metadata.annotations[kubectl.kubernetes.io/restartedAt]: <time of approval>",
		Rollback: "Not needed: pods are recreated from the same template.",
	}, nil
}

func applyRestart(ctx context.Context, env *Env, args json.RawMessage) (string, error) {
	var a workloadArgs
	if err := decode(args, &a); err != nil {
		return "", err
	}
	res, err := workloadGVR(a.Kind)
	if err != nil {
		return "", err
	}
	patch := fmt.Sprintf(`{"spec":{"template":{"metadata":{"annotations":{"kubectl.kubernetes.io/restartedAt":%q}}}}}`, time.Now().UTC().Format(time.RFC3339))
	if err := patchWorkload(ctx, env, res, a.Namespace, a.Name, []byte(patch)); err != nil {
		return "", err
	}
	return fmt.Sprintf("restarted %s %s/%s", a.Kind, a.Namespace, a.Name), nil
}

func planScale(ctx context.Context, env *Env, args json.RawMessage) (*Proposal, error) {
	var a workloadArgs
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	if a.Replicas == nil || *a.Replicas < 0 || *a.Replicas > 50 {
		return nil, errdefs.New(errdefs.KindInvalidArgument, "replicas must be between 0 and 50")
	}
	res, err := workloadGVR(a.Kind)
	if err != nil || res == "daemonsets" {
		return nil, errdefs.New(errdefs.KindInvalidArgument, "kind must be Deployment or StatefulSet")
	}
	u, err := getWorkload(ctx, env, res, a.Namespace, a.Name)
	if err != nil {
		return nil, err
	}
	cur, found, _ := unstructured.NestedInt64(u.Object, "spec", "replicas")
	if !found {
		cur = 1
	}
	return &Proposal{
		Summary:  fmt.Sprintf("Scale %s %s/%s from %d to %d replicas", a.Kind, a.Namespace, a.Name, cur, *a.Replicas),
		Diff:     fmt.Sprintf("- spec.replicas: %d\n+ spec.replicas: %d", cur, *a.Replicas),
		Rollback: fmt.Sprintf("Scale back to %d replicas.", cur),
	}, nil
}

func applyScale(ctx context.Context, env *Env, args json.RawMessage) (string, error) {
	var a workloadArgs
	if err := decode(args, &a); err != nil {
		return "", err
	}
	res, err := workloadGVR(a.Kind)
	if err != nil || a.Replicas == nil {
		return "", errdefs.New(errdefs.KindInvalidArgument, "kind and replicas are required")
	}
	if err := patchWorkload(ctx, env, res, a.Namespace, a.Name, fmt.Appendf(nil, `{"spec":{"replicas":%d}}`, *a.Replicas)); err != nil {
		return "", err
	}
	return fmt.Sprintf("scaled %s %s/%s to %d replicas", a.Kind, a.Namespace, a.Name, *a.Replicas), nil
}

func getWorkload(ctx context.Context, env *Env, resource, ns, name string) (*unstructured.Unstructured, error) {
	u, err := env.Clients.Dynamic.Resource(appsGVR(resource)).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, kube.Classify(err)
	}
	return u, nil
}

func patchWorkload(ctx context.Context, env *Env, resource, ns, name string, patch []byte) error {
	_, err := env.Clients.Dynamic.Resource(appsGVR(resource)).Namespace(ns).Patch(ctx, name, types.MergePatchType, patch,
		metav1.PatchOptions{FieldManager: fieldManager})
	return kube.Classify(err)
}

type undoArgs struct {
	Namespace  string `json:"namespace"`
	Name       string `json:"name"`
	ToRevision int    `json:"to_revision"`
}

// undoTarget finds the Deployment and the ReplicaSet to restore.
func undoTarget(ctx context.Context, env *Env, a undoArgs) (*appsv1.Deployment, *appsv1.ReplicaSet, int, error) {
	d, err := env.Clients.Kube.AppsV1().Deployments(a.Namespace).Get(ctx, a.Name, metav1.GetOptions{})
	if err != nil {
		return nil, nil, 0, kube.Classify(err)
	}
	l, err := env.Clients.Kube.AppsV1().ReplicaSets(a.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, nil, 0, kube.Classify(err)
	}
	var owned []*appsv1.ReplicaSet
	for i := range l.Items {
		if o := metav1.GetControllerOf(&l.Items[i]); o != nil && o.UID == d.UID {
			owned = append(owned, &l.Items[i])
		}
	}
	rev := func(rs *appsv1.ReplicaSet) int {
		n, _ := strconv.Atoi(rs.Annotations["deployment.kubernetes.io/revision"])
		return n
	}
	slices.SortFunc(owned, func(x, y *appsv1.ReplicaSet) int { return rev(y) - rev(x) })
	if len(owned) < 2 {
		return nil, nil, 0, errdefs.Newf(errdefs.KindFailedPrecondition, "deployment %s/%s has no earlier revision to roll back to", a.Namespace, a.Name)
	}
	current := rev(owned[0])
	for _, rs := range owned[1:] {
		if (a.ToRevision == 0 && rev(rs) < current) || rev(rs) == a.ToRevision {
			return d, rs, current, nil
		}
	}
	return nil, nil, 0, errdefs.Newf(errdefs.KindNotFound, "revision %d of deployment %s/%s not found", a.ToRevision, a.Namespace, a.Name)
}

func planUndo(ctx context.Context, env *Env, args json.RawMessage) (*Proposal, error) {
	var a undoArgs
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	d, rs, current, err := undoTarget(ctx, env, a)
	if err != nil {
		return nil, err
	}
	target, _ := strconv.Atoi(rs.Annotations["deployment.kubernetes.io/revision"])
	diff := aiops.TemplateDiff(&d.Spec.Template.Spec, &rs.Spec.Template.Spec)
	if len(diff) == 0 {
		diff = []string{"(pod templates are identical)"}
	}
	return &Proposal{
		Summary:  fmt.Sprintf("Roll back Deployment %s/%s from revision %d to revision %d", a.Namespace, a.Name, current, target),
		Diff:     strings.Join(diff, "\n"),
		Rollback: fmt.Sprintf("Roll forward again with rollout_undo to_revision=%d.", current),
	}, nil
}

func applyUndo(ctx context.Context, env *Env, args json.RawMessage) (string, error) {
	var a undoArgs
	if err := decode(args, &a); err != nil {
		return "", err
	}
	var target string
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		d, rs, _, err := undoTarget(ctx, env, a)
		if err != nil {
			return err
		}
		tmpl := rs.Spec.Template.DeepCopy()
		delete(tmpl.Labels, appsv1.DefaultDeploymentUniqueLabelKey)
		d.Spec.Template = *tmpl
		target = rs.Annotations["deployment.kubernetes.io/revision"]
		_, err = env.Clients.Kube.AppsV1().Deployments(a.Namespace).Update(ctx, d, metav1.UpdateOptions{FieldManager: fieldManager})
		return err
	})
	if err != nil {
		return "", kube.Classify(err)
	}
	return fmt.Sprintf("rolled back deployment %s/%s to the template of revision %s", a.Namespace, a.Name, target), nil
}

func planDeletePod(ctx context.Context, env *Env, args json.RawMessage) (*Proposal, error) {
	var a objectArgs
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	p, err := env.Clients.Kube.CoreV1().Pods(a.Namespace).Get(ctx, a.Name, metav1.GetOptions{})
	if err != nil {
		return nil, kube.Classify(err)
	}
	o := metav1.GetControllerOf(p)
	if o == nil {
		return nil, errdefs.Newf(errdefs.KindFailedPrecondition, "pod %s/%s has no controller; deleting it would not bring it back", a.Namespace, a.Name)
	}
	return &Proposal{
		Summary:  fmt.Sprintf("Delete pod %s/%s; its %s %s recreates it", a.Namespace, a.Name, o.Kind, o.Name),
		Diff:     "- Pod " + a.Namespace + "/" + a.Name,
		Rollback: "Not needed: the controller creates a replacement pod.",
	}, nil
}

func applyDeletePod(ctx context.Context, env *Env, args json.RawMessage) (string, error) {
	var a objectArgs
	if err := decode(args, &a); err != nil {
		return "", err
	}
	if err := env.Clients.Kube.CoreV1().Pods(a.Namespace).Delete(ctx, a.Name, metav1.DeleteOptions{}); err != nil {
		return "", kube.Classify(err)
	}
	return fmt.Sprintf("deleted pod %s/%s", a.Namespace, a.Name), nil
}

type patchArgs struct {
	Kind      string          `json:"kind"`
	Namespace string          `json:"namespace"`
	Name      string          `json:"name"`
	Patch     json.RawMessage `json:"patch"`
}

func (a *patchArgs) check(env *Env) (schema.GroupVersionResource, error) {
	gvr, namespaced, err := resolve(env.Clients, a.Kind)
	if err != nil {
		return gvr, err
	}
	if !namespaced {
		return gvr, errdefs.New(errdefs.KindInvalidArgument, "only namespaced objects can be patched")
	}
	if isSecret(gvr) {
		return gvr, errdefs.New(errdefs.KindPermissionDenied, "hangar does not modify Secrets")
	}
	var obj map[string]any
	if err := json.Unmarshal(a.Patch, &obj); err != nil || len(obj) == 0 {
		return gvr, errdefs.New(errdefs.KindInvalidArgument, "patch must be a non-empty JSON object")
	}
	return gvr, nil
}

func planPatch(ctx context.Context, env *Env, args json.RawMessage) (*Proposal, error) {
	var a patchArgs
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	gvr, err := a.check(env)
	if err != nil {
		return nil, err
	}
	ri := env.Clients.Dynamic.Resource(gvr).Namespace(a.Namespace)
	cur, err := ri.Get(ctx, a.Name, metav1.GetOptions{})
	if err != nil {
		return nil, kube.Classify(err)
	}
	after, err := ri.Patch(ctx, a.Name, types.MergePatchType, a.Patch, metav1.PatchOptions{DryRun: []string{metav1.DryRunAll}, FieldManager: fieldManager})
	if err != nil {
		return nil, errdefs.Wrap(errdefs.KindInvalidArgument, fmt.Errorf("the server rejected the patch in a dry run: %w", kube.Classify(err)))
	}
	diff, err := specDiff(cur, after)
	if err != nil {
		return nil, err
	}
	if diff == "" {
		return nil, errdefs.New(errdefs.KindInvalidArgument, "the patch changes nothing")
	}
	return &Proposal{
		Summary:  fmt.Sprintf("Patch %s %s/%s", cur.GetKind(), a.Namespace, a.Name),
		Diff:     diff,
		Rollback: "Apply the inverse change shown in the diff (the '-' lines).",
	}, nil
}

func applyPatch(ctx context.Context, env *Env, args json.RawMessage) (string, error) {
	var a patchArgs
	if err := decode(args, &a); err != nil {
		return "", err
	}
	gvr, err := a.check(env)
	if err != nil {
		return "", err
	}
	_, err = env.Clients.Dynamic.Resource(gvr).Namespace(a.Namespace).Patch(ctx, a.Name, types.MergePatchType, a.Patch,
		metav1.PatchOptions{FieldManager: fieldManager})
	if err != nil {
		return "", kube.Classify(err)
	}
	return fmt.Sprintf("patched %s %s/%s", a.Kind, a.Namespace, a.Name), nil
}

// specDiff is a unified diff of two objects without metadata noise and
// status.
func specDiff(before, after *unstructured.Unstructured) (string, error) {
	render := func(u *unstructured.Unstructured) (string, error) {
		c := u.DeepCopy()
		clean(c)
		unstructured.RemoveNestedField(c.Object, "status")
		for _, f := range []string{"resourceVersion", "generation", "uid", "creationTimestamp", "managedFields"} {
			unstructured.RemoveNestedField(c.Object, "metadata", f)
		}
		out, err := yaml.Marshal(c.Object)
		return string(out), err
	}
	a, err := render(before)
	if err != nil {
		return "", err
	}
	b, err := render(after)
	if err != nil {
		return "", err
	}
	if a == b {
		return "", nil
	}
	return difflib.GetUnifiedDiffString(difflib.UnifiedDiff{A: difflib.SplitLines(a), B: difflib.SplitLines(b), FromFile: "current", ToFile: "proposed", Context: 2})
}
