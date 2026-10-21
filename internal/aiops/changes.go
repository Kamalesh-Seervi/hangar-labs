package aiops

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
)

// Change is something that changed in the cluster.
type Change struct {
	At      time.Time `json:"at"`
	Kind    string    `json:"kind"`
	Object  ObjectRef `json:"object"`
	Summary string    `json:"summary"`
	Details []string  `json:"details,omitempty"`
}

// Change kinds.
const (
	ChangeRollout   = "rollout"
	ChangeScale     = "scale"
	ChangeArgoSync  = "argocd-sync"
	ChangeArgoError = "argocd-sync-failed"
)

const revisionAnnotation = "deployment.kubernetes.io/revision"

// Changes derives what changed since a point in time: Deployment rollouts
// (with the pod-template differences between the two newest revisions),
// scaling, and Argo CD syncs. Newest first.
func Changes(s *Snapshot, since time.Time) []Change {
	var out []Change
	byDeploy := map[string][]*appsv1.ReplicaSet{}
	for i := range s.ReplicaSets {
		rs := &s.ReplicaSets[i]
		if o := metav1.GetControllerOf(rs); o != nil && o.Kind == "Deployment" {
			k := key(rs.Namespace, o.Name)
			byDeploy[k] = append(byDeploy[k], rs)
		}
	}
	for k, sets := range byDeploy {
		slices.SortFunc(sets, func(a, b *appsv1.ReplicaSet) int { return revision(b) - revision(a) })
		newest := sets[0]
		if newest.CreationTimestamp.Time.Before(since) {
			continue
		}
		ns, name, _ := strings.Cut(k, "/")
		ref := ObjectRef{Kind: "Deployment", Namespace: ns, Name: name}
		c := Change{
			At: newest.CreationTimestamp.Time, Kind: ChangeRollout, Object: ref,
			Summary: fmt.Sprintf("%s rolled out revision %d", ref, revision(newest)),
		}
		if len(sets) > 1 {
			c.Details = TemplateDiff(&sets[1].Spec.Template.Spec, &newest.Spec.Template.Spec)
		} else {
			c.Summary = fmt.Sprintf("%s was created", ref)
		}
		out = append(out, c)
	}
	for i := range s.Events {
		e := &s.Events[i]
		if e.Reason == "ScalingReplicaSet" && !EventTime(e).Before(since) {
			out = append(out, Change{
				At: EventTime(e), Kind: ChangeScale,
				Object:  ObjectRef{Kind: e.InvolvedObject.Kind, Namespace: e.InvolvedObject.Namespace, Name: e.InvolvedObject.Name},
				Summary: oneLine(e.Message),
			})
		}
	}
	for _, a := range s.Custom["Application"] {
		ref := ObjectRef{Kind: "Application", Namespace: a.GetNamespace(), Name: a.GetName()}
		history, _, _ := unstructured.NestedSlice(a.Object, "status", "history")
		for _, h := range history {
			hm, _ := h.(map[string]any)
			at, err := time.Parse(time.RFC3339, str(hm, "deployedAt"))
			if err != nil || at.Before(since) {
				continue
			}
			out = append(out, Change{
				At: at, Kind: ChangeArgoSync, Object: ref,
				Summary: fmt.Sprintf("Argo CD synced %s to revision %s", a.GetName(), shortRev(str(hm, "revision"))),
			})
		}
		phase, _, _ := unstructured.NestedString(a.Object, "status", "operationState", "phase")
		finished, _, _ := unstructured.NestedString(a.Object, "status", "operationState", "finishedAt")
		if at, err := time.Parse(time.RFC3339, finished); err == nil && !at.Before(since) && (phase == "Failed" || phase == "Error") {
			msg, _, _ := unstructured.NestedString(a.Object, "status", "operationState", "message")
			out = append(out, Change{
				At: at, Kind: ChangeArgoError, Object: ref,
				Summary: fmt.Sprintf("Argo CD sync of %s failed: %s", a.GetName(), truncate(oneLine(msg), 200)),
			})
		}
	}
	slices.SortStableFunc(out, func(a, b Change) int { return b.At.Compare(a.At) })
	return out
}

func revision(rs *appsv1.ReplicaSet) int {
	n, _ := strconv.Atoi(rs.Annotations[revisionAnnotation])
	return n
}

func shortRev(r string) string {
	if len(r) > 10 {
		return r[:10]
	}
	return r
}

// TemplateDiff describes how a pod template changed, by container: images,
// environment variable names (values are never compared or shown), resources,
// commands and probes, and referenced ConfigMaps and Secrets.
func TemplateDiff(old, cur *corev1.PodSpec) []string {
	var out []string
	oldC := map[string]*corev1.Container{}
	for i := range old.Containers {
		oldC[old.Containers[i].Name] = &old.Containers[i]
	}
	for i := range cur.Containers {
		c := &cur.Containers[i]
		o, ok := oldC[c.Name]
		if !ok {
			out = append(out, fmt.Sprintf("container %s added (image %s)", c.Name, c.Image))
			continue
		}
		delete(oldC, c.Name)
		if o.Image != c.Image {
			out = append(out, fmt.Sprintf("container %s image: %s → %s", c.Name, o.Image, c.Image))
		}
		if added, removed := diffNames(envNames(o.Env), envNames(c.Env)); len(added)+len(removed) > 0 {
			out = append(out, fmt.Sprintf("container %s env vars%s%s", c.Name, list(" added ", added), list(" removed ", removed)))
		} else if !slices.EqualFunc(o.Env, c.Env, envEqual) {
			out = append(out, fmt.Sprintf("container %s env values or references changed", c.Name))
		}
		if o.Resources.String() != c.Resources.String() {
			out = append(out, fmt.Sprintf("container %s resources: %s → %s", c.Name, resources(o.Resources), resources(c.Resources)))
		}
		if !slices.Equal(o.Command, c.Command) || !slices.Equal(o.Args, c.Args) {
			out = append(out, fmt.Sprintf("container %s command or args changed", c.Name))
		}
		if o.LivenessProbe.String() != c.LivenessProbe.String() || o.ReadinessProbe.String() != c.ReadinessProbe.String() {
			out = append(out, fmt.Sprintf("container %s probes changed", c.Name))
		}
	}
	for name := range oldC {
		out = append(out, fmt.Sprintf("container %s removed", name))
	}
	if added, removed := diffNames(volumeRefs(old), volumeRefs(cur)); len(added)+len(removed) > 0 {
		out = append(out, "volumes"+list(" added ", added)+list(" removed ", removed))
	}
	slices.Sort(out)
	return out
}

func envNames(env []corev1.EnvVar) []string {
	out := make([]string, 0, len(env))
	for _, e := range env {
		out = append(out, e.Name)
	}
	return out
}

func envEqual(a, b corev1.EnvVar) bool {
	return a.Name == b.Name && a.Value == b.Value && a.ValueFrom.String() == b.ValueFrom.String()
}

func volumeRefs(spec *corev1.PodSpec) []string {
	var out []string
	for i := range spec.Volumes {
		v := &spec.Volumes[i]
		switch {
		case v.ConfigMap != nil:
			out = append(out, "configmap/"+v.ConfigMap.Name)
		case v.Secret != nil:
			out = append(out, "secret/"+v.Secret.SecretName)
		case v.PersistentVolumeClaim != nil:
			out = append(out, "pvc/"+v.PersistentVolumeClaim.ClaimName)
		}
	}
	return out
}

func resources(r corev1.ResourceRequirements) string {
	var parts []string
	for _, n := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		if q, ok := r.Requests[n]; ok {
			parts = append(parts, "requests."+string(n)+"="+q.String())
		}
		if q, ok := r.Limits[n]; ok {
			parts = append(parts, "limits."+string(n)+"="+q.String())
		}
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ",")
}

func diffNames(old, cur []string) (added, removed []string) {
	for _, n := range cur {
		if !slices.Contains(old, n) {
			added = append(added, n)
		}
	}
	for _, n := range old {
		if !slices.Contains(cur, n) {
			removed = append(removed, n)
		}
	}
	return added, removed
}

func list(prefix string, items []string) string {
	if len(items) == 0 {
		return ""
	}
	return prefix + strings.Join(items, ", ")
}

// Edge relates an object to a neighbor.
type Edge struct {
	Relation string    `json:"relation"`
	Object   ObjectRef `json:"object"`
	Note     string    `json:"note,omitempty"`
}

// Neighbors lists objects related to ref, for blast-radius questions:
// controllers and the pods they run, Services selecting them, routes to
// those Services, referenced volumes, and nodes.
func Neighbors(s *Snapshot, ref ObjectRef) []Edge {
	x := newIndex(s)
	var out []Edge
	add := func(rel string, o ObjectRef, note string) {
		out = append(out, Edge{Relation: rel, Object: o, Note: note})
	}
	pods := x.podsOf(ref)
	for _, p := range pods {
		if ref.Kind != "Pod" {
			add("runs", ObjectRef{Kind: "Pod", Namespace: p.Namespace, Name: p.Name}, string(p.Status.Phase))
		}
	}
	if ref.Kind == "Pod" && len(pods) == 1 {
		p := pods[0]
		if wl := x.workloadOf(p); wl != ref {
			add("owned-by", wl, "")
		}
		if p.Spec.NodeName != "" {
			add("scheduled-on", ObjectRef{Kind: "Node", Name: p.Spec.NodeName}, "")
		}
	}
	if len(pods) > 0 {
		spec := &pods[0].Spec
		for _, v := range volumeRefs(spec) {
			kind, name, _ := strings.Cut(v, "/")
			add("mounts", ObjectRef{Kind: map[string]string{"configmap": "ConfigMap", "secret": "Secret", "pvc": "PersistentVolumeClaim"}[kind], Namespace: ref.Namespace, Name: name}, "")
		}
	}
	services := map[string]bool{}
	for i := range s.Services {
		svc := &s.Services[i]
		if svc.Namespace != ref.Namespace || len(svc.Spec.Selector) == 0 {
			continue
		}
		sel := labels.SelectorFromSet(svc.Spec.Selector)
		selected := ref.Kind == "Service" && svc.Name == ref.Name
		for _, p := range pods {
			if sel.Matches(labels.Set(p.Labels)) {
				selected = true
			}
		}
		if !selected {
			continue
		}
		services[svc.Name] = true
		if ref.Kind != "Service" {
			add("exposed-by", ObjectRef{Kind: "Service", Namespace: svc.Namespace, Name: svc.Name}, "")
		} else {
			for _, p := range x.podsSelectedBy(svc.Namespace, svc.Spec.Selector) {
				add("routes-to", ObjectRef{Kind: "Pod", Namespace: p.Namespace, Name: p.Name}, string(p.Status.Phase))
			}
		}
	}
	for _, r := range s.Custom["HTTPRoute"] {
		rules, _, _ := unstructured.NestedSlice(r.Object, "spec", "rules")
		for _, rule := range rules {
			rm, _ := rule.(map[string]any)
			backends, _, _ := unstructured.NestedSlice(rm, "backendRefs")
			for _, b := range backends {
				bm, _ := b.(map[string]any)
				if r.GetNamespace() == ref.Namespace && services[str(bm, "name")] {
					hosts, _, _ := unstructured.NestedStringSlice(r.Object, "spec", "hostnames")
					add("reached-via", ObjectRef{Kind: "HTTPRoute", Namespace: r.GetNamespace(), Name: r.GetName()}, strings.Join(hosts, ","))
				}
			}
		}
	}
	if ref.Kind == "Node" {
		for i := range s.Pods {
			if p := &s.Pods[i]; p.Spec.NodeName == ref.Name {
				add("hosts", ObjectRef{Kind: "Pod", Namespace: p.Namespace, Name: p.Name}, string(p.Status.Phase))
			}
		}
	}
	return out
}

// podsOf returns the pods behind a workload, or the pod itself.
func (x *index) podsOf(ref ObjectRef) []*corev1.Pod {
	var out []*corev1.Pod
	for i := range x.s.Pods {
		p := &x.s.Pods[i]
		if p.Namespace != ref.Namespace {
			continue
		}
		if (ref.Kind == "Pod" && p.Name == ref.Name) || x.workloadOf(p) == ref {
			out = append(out, p)
		}
	}
	return out
}
