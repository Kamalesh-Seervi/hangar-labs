// Package aiops turns cluster state into problems: a snapshot of the
// objects that matter, deterministic detection rules that need no AI, a
// change timeline ("what changed right before it broke?"), topology for
// blast radius, and correlation of findings into problems with a lifecycle.
package aiops

import (
	"context"
	"fmt"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/kube"
)

// Snapshot is a point-in-time view of the objects detection needs. Secrets
// are never part of it.
type Snapshot struct {
	Target         string
	At             time.Time
	Pods           []corev1.Pod
	Events         []corev1.Event
	Deployments    []appsv1.Deployment
	ReplicaSets    []appsv1.ReplicaSet
	StatefulSets   []appsv1.StatefulSet
	DaemonSets     []appsv1.DaemonSet
	Jobs           []batchv1.Job
	Services       []corev1.Service
	EndpointSlices []discoveryv1.EndpointSlice
	PVCs           []corev1.PersistentVolumeClaim
	Nodes          []corev1.Node
	// Custom holds optional custom resources by kind (HTTPRoute,
	// Certificate, Application, Rollout); absent CRDs are skipped.
	Custom map[string][]unstructured.Unstructured
	// Warnings note resources that could not be read (say, RBAC).
	Warnings []string
}

// CustomResources are the CRDs detection understands.
var CustomResources = map[string]schema.GroupVersionResource{
	"HTTPRoute":   {Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"},
	"Certificate": {Group: "cert-manager.io", Version: "v1", Resource: "certificates"},
	"Application": {Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"},
	"Rollout":     {Group: "argoproj.io", Version: "v1alpha1", Resource: "rollouts"},
}

// Collector lists cluster state.
type Collector struct {
	Target string
	Kube   kubernetes.Interface
	// Dynamic reads custom resources; nil skips them.
	Dynamic dynamic.Interface
	// Namespace limits collection; empty means all namespaces.
	Namespace string
	Now       func() time.Time
}

// EventWindow bounds which warning events a snapshot keeps.
const EventWindow = time.Hour

// Collect lists everything concurrently. Lists are served from the API
// server's watch cache (resourceVersion=0), which is cheap even on large
// clusters. It fails only if nothing could be read.
func (c *Collector) Collect(ctx context.Context) (*Snapshot, error) {
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	s := &Snapshot{Target: c.Target, At: now(), Custom: map[string][]unstructured.Unstructured{}}
	opts := metav1.ListOptions{ResourceVersion: "0"}
	ns := c.Namespace

	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		failures int
		lastErr  error
		tasks    int
	)
	run := func(what string, optional bool, f func() error) {
		tasks++
		wg.Go(func() {
			err := f()
			if err == nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if optional && apierrors.IsNotFound(err) {
				return // CRD not installed
			}
			failures++
			lastErr = err
			if apierrors.IsForbidden(err) {
				s.Warnings = append(s.Warnings, "no permission to list "+what)
				return
			}
			s.Warnings = append(s.Warnings, fmt.Sprintf("listing %s: %v", what, err))
		})
	}
	core, apps := c.Kube.CoreV1(), c.Kube.AppsV1()
	run("pods", false, func() error {
		l, err := core.Pods(ns).List(ctx, opts)
		if err == nil {
			s.Pods = stripPods(l.Items)
		}
		return err
	})
	run("events", false, func() error {
		l, err := core.Events(ns).List(ctx, metav1.ListOptions{ResourceVersion: "0", FieldSelector: "type=Warning"})
		if err == nil {
			s.Events = recentEvents(l.Items, s.At)
		}
		return err
	})
	run("deployments", false, func() error {
		l, err := apps.Deployments(ns).List(ctx, opts)
		if err == nil {
			s.Deployments = l.Items
			for i := range s.Deployments {
				s.Deployments[i].ManagedFields = nil
				scrubPodSpec(&s.Deployments[i].Spec.Template.Spec)
			}
		}
		return err
	})
	run("replicasets", false, func() error {
		l, err := apps.ReplicaSets(ns).List(ctx, opts)
		if err == nil {
			s.ReplicaSets = l.Items
			for i := range s.ReplicaSets {
				s.ReplicaSets[i].ManagedFields = nil
				scrubPodSpec(&s.ReplicaSets[i].Spec.Template.Spec)
			}
		}
		return err
	})
	run("statefulsets", false, func() error {
		l, err := apps.StatefulSets(ns).List(ctx, opts)
		if err == nil {
			s.StatefulSets = l.Items
			for i := range s.StatefulSets {
				s.StatefulSets[i].ManagedFields = nil
				scrubPodSpec(&s.StatefulSets[i].Spec.Template.Spec)
			}
		}
		return err
	})
	run("daemonsets", false, func() error {
		l, err := apps.DaemonSets(ns).List(ctx, opts)
		if err == nil {
			s.DaemonSets = l.Items
			for i := range s.DaemonSets {
				s.DaemonSets[i].ManagedFields = nil
				scrubPodSpec(&s.DaemonSets[i].Spec.Template.Spec)
			}
		}
		return err
	})
	run("jobs", false, func() error {
		l, err := c.Kube.BatchV1().Jobs(ns).List(ctx, opts)
		if err == nil {
			s.Jobs = l.Items
			for i := range s.Jobs {
				s.Jobs[i].ManagedFields = nil
				scrubPodSpec(&s.Jobs[i].Spec.Template.Spec)
			}
		}
		return err
	})
	run("services", false, func() error {
		l, err := core.Services(ns).List(ctx, opts)
		if err == nil {
			s.Services = l.Items
		}
		return err
	})
	run("endpointslices", false, func() error {
		l, err := c.Kube.DiscoveryV1().EndpointSlices(ns).List(ctx, opts)
		if err == nil {
			s.EndpointSlices = l.Items
		}
		return err
	})
	run("persistentvolumeclaims", false, func() error {
		l, err := core.PersistentVolumeClaims(ns).List(ctx, opts)
		if err == nil {
			s.PVCs = l.Items
		}
		return err
	})
	if ns == "" {
		run("nodes", false, func() error {
			l, err := core.Nodes().List(ctx, opts)
			if err == nil {
				s.Nodes = l.Items
				for i := range s.Nodes {
					s.Nodes[i].ManagedFields, s.Nodes[i].Status.Images = nil, nil
				}
			}
			return err
		})
	}
	if c.Dynamic != nil {
		for kind, gvr := range CustomResources {
			run(gvr.Resource, true, func() error {
				l, err := c.Dynamic.Resource(gvr).Namespace(ns).List(ctx, opts)
				if err != nil {
					return err
				}
				for i := range l.Items {
					unstructured.RemoveNestedField(l.Items[i].Object, "metadata", "managedFields")
				}
				mu.Lock()
				s.Custom[kind] = l.Items
				mu.Unlock()
				return nil
			})
		}
	}
	wg.Wait()
	if failures == tasks {
		return nil, kube.Classify(lastErr)
	}
	return s, nil
}

func stripPods(pods []corev1.Pod) []corev1.Pod {
	for i := range pods {
		pods[i].ManagedFields = nil
		scrubPodSpec(&pods[i].Spec)
	}
	return pods
}

// ScrubbedValue replaces environment variable values in snapshots.
const ScrubbedValue = "<hidden>"

// scrubPodSpec blanks literal environment values, which often hold secrets,
// keeping names and valueFrom references for diffs and debugging.
func scrubPodSpec(spec *corev1.PodSpec) {
	for _, cs := range [][]corev1.Container{spec.InitContainers, spec.Containers} {
		for i := range cs {
			for j := range cs[i].Env {
				if cs[i].Env[j].Value != "" {
					cs[i].Env[j].Value = ScrubbedValue
				}
			}
		}
	}
}

func recentEvents(events []corev1.Event, now time.Time) []corev1.Event {
	out := events[:0]
	for i := range events {
		if e := &events[i]; now.Sub(EventTime(e)) <= EventWindow {
			e.ManagedFields = nil
			out = append(out, *e)
		}
	}
	return out
}

// EventTime is when an event last happened, across the event API's
// several timestamp fields.
func EventTime(e *corev1.Event) time.Time {
	switch {
	case !e.LastTimestamp.IsZero():
		return e.LastTimestamp.Time
	case e.Series != nil && !e.Series.LastObservedTime.IsZero():
		return e.Series.LastObservedTime.Time
	case !e.EventTime.IsZero():
		return e.EventTime.Time
	default:
		return e.FirstTimestamp.Time
	}
}
