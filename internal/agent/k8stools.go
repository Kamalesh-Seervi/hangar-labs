package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/aiops"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/aiops/signals"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/kube"
)

func readTools() []*Tool {
	return []*Tool{
		{
			Name:        "list_problems",
			Description: "List the target's current problems (detected by hangar's deterministic rules) with their findings.",
			Parameters:  object(nil, map[string]any{}),
			Run:         listProblems,
		},
		{
			Name: "describe",
			Description: "Summarize a Kubernetes object like 'kubectl describe': for pods, container states, restarts, last " +
				"terminations and probes; for workloads, replica status and conditions; plus recent warning events.",
			Parameters: object([]string{"kind", "name"}, map[string]any{
				"kind": strProp("Kind or resource, e.g. Pod, deployment, svc, httproute"), "namespace": strProp("Namespace (omit for cluster-scoped)"),
				"name": strProp("Object name"),
			}),
			Run: describe,
		},
		{
			Name:        "get",
			Description: "Get a Kubernetes object as YAML (managed fields removed, environment values hidden, Secret data never shown).",
			Parameters: object([]string{"kind", "name"}, map[string]any{
				"kind": strProp("Kind or resource"), "namespace": strProp("Namespace (omit for cluster-scoped)"), "name": strProp("Object name"),
			}),
			Run: getObject,
		},
		{
			Name:        "list",
			Description: "List Kubernetes objects of a kind with a status summary and age.",
			Parameters: object([]string{"kind"}, map[string]any{
				"kind": strProp("Kind or resource"), "namespace": strProp("Namespace; omit for all namespaces"),
				"label_selector": strProp("Optional label selector, e.g. app=web"),
			}),
			Run: listObjects,
		},
		{
			Name:        "events",
			Description: "Recent Kubernetes events, newest first, for a namespace or one object.",
			Parameters: object([]string{"namespace"}, map[string]any{
				"namespace": strProp("Namespace"), "kind": strProp("Optional kind of the involved object"), "name": strProp("Optional object name"),
				"warnings_only": boolProp("Only Warning events (default true)"),
			}),
			Run: events,
		},
		{
			Name:        "logs",
			Description: "Tail a container's logs (repeated lines collapsed). Use previous=true for the last crashed instance.",
			Parameters: object([]string{"namespace", "pod"}, map[string]any{
				"namespace": strProp("Namespace"), "pod": strProp("Pod name"), "container": strProp("Container; defaults to the failing or first container"),
				"previous": boolProp("Logs of the previous (crashed) container instance"), "tail_lines": intProp("Lines to return (default 100, max 500)"),
			}),
			Run: logs,
		},
		{
			Name: "log_patterns",
			Description: "Cluster the recent logs of a workload's pods (or one pod), including crashed instances, into templates with Drain: " +
				"count, first and last time and a sample per template, errors first. Templates that appeared only in the newest rollout " +
				"revision are marked NEW. Far more compact than raw logs; use it before 'logs'.",
			Parameters: object([]string{"namespace", "name"}, map[string]any{
				"namespace": strProp("Namespace"), "name": strProp("Workload or pod name"),
				"kind":        map[string]any{"type": "string", "enum": []string{"Deployment", "StatefulSet", "DaemonSet", "Pod"}, "description": "Kind of the named object (found automatically if omitted)"},
				"minutes":     intProp("Look-back window in minutes (default 60)"),
				"errors_only": boolProp("Only error-like templates"),
			}),
			Run: logPatterns,
		},
		{
			Name:        "topology",
			Description: "Objects related to one object: owners, pods, Services, routes, mounted ConfigMaps/Secrets/PVCs and nodes. Use it for blast radius.",
			Parameters: object([]string{"kind", "name"}, map[string]any{
				"kind": strProp("Pod, Deployment, StatefulSet, DaemonSet, Service or Node"), "namespace": strProp("Namespace"), "name": strProp("Name"),
			}),
			Run: topology,
		},
		{
			Name:        "recent_changes",
			Description: "What changed recently: Deployment rollouts with image/env/resource/probe differences, scaling and Argo CD syncs. Newest first.",
			Parameters: object(nil, map[string]any{
				"minutes": intProp("Look-back window in minutes (default 120)"), "namespace": strProp("Optional namespace filter"),
			}),
			Run: recentChanges,
		},
		{
			Name: "promql",
			Description: "Run a PromQL query against the target's Prometheus. Instant by default; with minutes > 0 a range query, " +
				"summarized per series as min/max/avg/last and trend.",
			Parameters: object([]string{"query"}, map[string]any{
				"query": strProp("PromQL expression"), "minutes": intProp("Range in minutes (0 = instant query)"),
			}),
			Run: promql,
		},
		{
			Name: "logql",
			Description: "Search logs in the target's Loki with a LogQL query. In hangar labs, streams have the labels k8s_namespace_name, " +
				"k8s_pod_name, k8s_container_name, k8s_deployment_name and service_name, e.g. {k8s_namespace_name=\"shop\"} |= \"error\"; " +
				"other Lokis often use namespace and pod. When nothing matches, the result lists the labels this Loki has.",
			Parameters: object([]string{"query"}, map[string]any{
				"query": strProp("LogQL log query"), "minutes": intProp("Look-back window (default 30)"), "limit": intProp("Max lines (default 100, max 500)"),
			}),
			Run: logql,
		},
		{
			Name:        "search_runbooks",
			Description: "Search hangar's runbooks for diagnosis and fix procedures, e.g. 'crashloop', 'oomkilled', 'image pull'.",
			Parameters:  object([]string{"query"}, map[string]any{"query": strProp("Search terms")}),
			Run:         searchRunbooks,
		},
	}
}

type objectArgs struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

var kindAliases = map[string]string{
	"po": "pods", "svc": "services", "deploy": "deployments", "rs": "replicasets", "sts": "statefulsets", "ds": "daemonsets",
	"cm": "configmaps", "pvc": "persistentvolumeclaims", "pv": "persistentvolumes", "ns": "namespaces", "no": "nodes",
	"ing": "ingresses", "ev": "events", "hpa": "horizontalpodautoscalers", "sa": "serviceaccounts", "cj": "cronjobs",
	"ep": "endpoints", "netpol": "networkpolicies", "app": "applications", "cert": "certificates",
}

// resolve maps a user-supplied kind ("Deployment", "deploy", "httproute",
// "certificates.cert-manager.io") to a resource.
func resolve(c *kube.Clients, kind string) (schema.GroupVersionResource, bool, error) {
	k := strings.ToLower(strings.TrimSpace(kind))
	if a, ok := kindAliases[k]; ok {
		k = a
	}
	partial := schema.GroupVersionResource{Resource: k}
	if res, group, ok := strings.Cut(k, "."); ok {
		partial = schema.GroupVersionResource{Group: group, Resource: res}
	}
	gvr, err := c.Mapper.ResourceFor(partial)
	if err != nil {
		return schema.GroupVersionResource{}, false, errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "unknown kind %q", kind),
			"use a kind such as Pod, Deployment, Service or a resource name such as httproutes")
	}
	gvk, err := c.Mapper.KindFor(gvr)
	if err != nil {
		return schema.GroupVersionResource{}, false, err
	}
	m, err := c.Mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if err != nil {
		return schema.GroupVersionResource{}, false, err
	}
	return gvr, m.Scope.Name() == "namespace", nil
}

func isSecret(gvr schema.GroupVersionResource) bool {
	return gvr.Group == "" && gvr.Resource == "secrets"
}

func getObject(ctx context.Context, env *Env, args json.RawMessage) (string, error) {
	var a objectArgs
	if err := decode(args, &a); err != nil {
		return "", err
	}
	gvr, namespaced, err := resolve(env.Clients, a.Kind)
	if err != nil {
		return "", err
	}
	ns := ""
	if namespaced {
		ns = a.Namespace
	}
	if isSecret(gvr) {
		m, err := env.Clients.Metadata.Resource(gvr).Namespace(ns).Get(ctx, a.Name, metav1.GetOptions{})
		if err != nil {
			return "", kube.Classify(err)
		}
		m.ManagedFields = nil
		out, err := yaml.Marshal(m.ObjectMeta)
		return "# Secret metadata only; hangar never reads Secret values.\n" + string(out), err
	}
	u, err := env.Clients.Dynamic.Resource(gvr).Namespace(ns).Get(ctx, a.Name, metav1.GetOptions{})
	if err != nil {
		return "", kube.Classify(err)
	}
	clean(u)
	out, err := yaml.Marshal(u.Object)
	return string(out), err
}

// clean removes noise and hides environment values in any pod spec.
func clean(u *unstructured.Unstructured) {
	u.SetManagedFields(nil)
	if ann := u.GetAnnotations(); ann != nil {
		delete(ann, "kubectl.kubernetes.io/last-applied-configuration")
		u.SetAnnotations(ann)
	}
	for _, path := range [][]string{{"spec"}, {"spec", "template", "spec"}, {"spec", "jobTemplate", "spec", "template", "spec"}} {
		for _, field := range []string{"containers", "initContainers"} {
			cs, ok, _ := unstructured.NestedSlice(u.Object, append(path, field)...)
			if !ok {
				continue
			}
			for _, c := range cs {
				cm, _ := c.(map[string]any)
				env, _ := cm["env"].([]any)
				for _, e := range env {
					if em, ok := e.(map[string]any); ok && em["value"] != nil {
						em["value"] = aiops.ScrubbedValue
					}
				}
			}
			_ = unstructured.SetNestedSlice(u.Object, cs, append(path, field)...)
		}
	}
}

type listArgs struct {
	Kind          string `json:"kind"`
	Namespace     string `json:"namespace"`
	LabelSelector string `json:"label_selector"`
}

const maxListItems = 100

func listObjects(ctx context.Context, env *Env, args json.RawMessage) (string, error) {
	var a listArgs
	if err := decode(args, &a); err != nil {
		return "", err
	}
	gvr, namespaced, err := resolve(env.Clients, a.Kind)
	if err != nil {
		return "", err
	}
	ns := ""
	if namespaced {
		ns = a.Namespace
	}
	opts := metav1.ListOptions{LabelSelector: a.LabelSelector, Limit: maxListItems + 1}
	var b strings.Builder
	now := env.Now(ctx)
	if isSecret(gvr) {
		l, err := env.Clients.Metadata.Resource(gvr).Namespace(ns).List(ctx, opts)
		if err != nil {
			return "", kube.Classify(err)
		}
		b.WriteString("NAMESPACE\tNAME\tAGE\n")
		for i := range l.Items {
			m := &l.Items[i]
			if i == maxListItems {
				b.WriteString("[more items not shown; narrow with namespace or label_selector]\n")
				break
			}
			fmt.Fprintf(&b, "%s\t%s\t%s\n", m.Namespace, m.Name, age(now, m.CreationTimestamp.Time))
		}
		return b.String(), nil
	}
	l, err := env.Clients.Dynamic.Resource(gvr).Namespace(ns).List(ctx, opts)
	if err != nil {
		return "", kube.Classify(err)
	}
	if len(l.Items) == 0 {
		return "no " + gvr.Resource + " found", nil
	}
	b.WriteString("NAMESPACE\tNAME\tSTATUS\tAGE\n")
	for i := range l.Items {
		if i == maxListItems {
			b.WriteString("[more items not shown; narrow with namespace or label_selector]\n")
			break
		}
		u := &l.Items[i]
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\n", dash(u.GetNamespace()), u.GetName(), statusSummary(u, gvr.Resource), age(now, u.GetCreationTimestamp().Time))
	}
	return b.String(), nil
}

// statusSummary condenses an object's status into a few words.
func statusSummary(u *unstructured.Unstructured, resource string) string {
	obj := u.Object
	if phase, ok, _ := unstructured.NestedString(obj, "status", "phase"); ok {
		if resource == "pods" {
			restarts := int64(0)
			ready, total := 0, 0
			waiting := ""
			cs, _, _ := unstructured.NestedSlice(obj, "status", "containerStatuses")
			for _, c := range cs {
				cm, _ := c.(map[string]any)
				total++
				if r, _ := cm["ready"].(bool); r {
					ready++
				}
				if n, ok := cm["restartCount"].(int64); ok {
					restarts += n
				}
				if w, ok, _ := unstructured.NestedString(cm, "state", "waiting", "reason"); ok && waiting == "" {
					waiting = w
				}
			}
			if waiting != "" {
				phase = waiting
			}
			return fmt.Sprintf("%s %d/%d ready, %d restarts", phase, ready, total, restarts)
		}
		return phase
	}
	if desired, ok, _ := unstructured.NestedInt64(obj, "spec", "replicas"); ok {
		ready, _, _ := unstructured.NestedInt64(obj, "status", "readyReplicas")
		return fmt.Sprintf("%d/%d ready", ready, desired)
	}
	conds, _, _ := unstructured.NestedSlice(obj, "status", "conditions")
	for _, c := range conds {
		cm, _ := c.(map[string]any)
		if t, _ := cm["type"].(string); t == "Ready" || t == "Available" || t == "Accepted" {
			s, _ := cm["status"].(string)
			return t + "=" + s
		}
	}
	if h, ok, _ := unstructured.NestedString(obj, "status", "health", "status"); ok {
		sync, _, _ := unstructured.NestedString(obj, "status", "sync", "status")
		return h + "/" + sync
	}
	return "-"
}

func describe(ctx context.Context, env *Env, args json.RawMessage) (string, error) {
	var a objectArgs
	if err := decode(args, &a); err != nil {
		return "", err
	}
	gvr, namespaced, err := resolve(env.Clients, a.Kind)
	if err != nil {
		return "", err
	}
	if gvr.Resource != "pods" {
		out, err := getObject(ctx, env, args)
		if err != nil {
			return "", err
		}
		ev := eventLines(ctx, env, a.Namespace, "", a.Name, true, 10)
		return out + "\nEvents:\n" + ev, nil
	}
	if !namespaced || a.Namespace == "" {
		return "", errdefs.New(errdefs.KindInvalidArgument, "namespace is required for pods")
	}
	p, err := env.Clients.Kube.CoreV1().Pods(a.Namespace).Get(ctx, a.Name, metav1.GetOptions{})
	if err != nil {
		return "", kube.Classify(err)
	}
	return describePod(p, env.Now(ctx)) + "\nEvents:\n" + eventLines(ctx, env, a.Namespace, "Pod", a.Name, false, 15), nil
}

func describePod(p *corev1.Pod, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Pod %s/%s\nPhase: %s  Node: %s  QoS: %s  Age: %s\n", p.Namespace, p.Name, p.Status.Phase,
		dash(p.Spec.NodeName), p.Status.QOSClass, age(now, p.CreationTimestamp.Time))
	if o := metav1.GetControllerOf(p); o != nil {
		fmt.Fprintf(&b, "Controlled by: %s/%s\n", o.Kind, o.Name)
	}
	if p.Status.Reason != "" || p.Status.Message != "" {
		fmt.Fprintf(&b, "Reason: %s %s\n", p.Status.Reason, p.Status.Message)
	}
	containers := slices.Concat(p.Spec.InitContainers, p.Spec.Containers)
	specs := make(map[string]*corev1.Container, len(containers))
	for i := range containers {
		specs[containers[i].Name] = &containers[i]
	}
	b.WriteString("Containers:\n")
	statuses := slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses)
	for i := range statuses {
		cs := &statuses[i]
		c := specs[cs.Name]
		if c == nil {
			c = &corev1.Container{}
		}
		fmt.Fprintf(&b, "- %s image=%s ready=%t restarts=%d\n", cs.Name, cs.Image, cs.Ready, cs.RestartCount)
		fmt.Fprintf(&b, "  state: %s\n", stateString(cs.State))
		if cs.LastTerminationState.Terminated != nil {
			fmt.Fprintf(&b, "  last state: %s\n", stateString(cs.LastTerminationState))
		}
		if r := c.Resources; len(r.Limits)+len(r.Requests) > 0 {
			fmt.Fprintf(&b, "  resources: requests=%s limits=%s\n", resourceList(r.Requests), resourceList(r.Limits))
		}
		for _, probe := range []struct {
			name string
			pr   *corev1.Probe
		}{{"liveness", c.LivenessProbe}, {"readiness", c.ReadinessProbe}, {"startup", c.StartupProbe}} {
			if name, pr := probe.name, probe.pr; pr != nil {
				fmt.Fprintf(&b, "  %s probe: %s delay=%ds period=%ds failureThreshold=%d\n", name, probeTarget(pr), pr.InitialDelaySeconds, pr.PeriodSeconds, pr.FailureThreshold)
			}
		}
		if len(c.Env) > 0 {
			names := make([]string, 0, len(c.Env))
			for _, e := range c.Env {
				names = append(names, e.Name)
			}
			fmt.Fprintf(&b, "  env vars (values hidden): %s\n", strings.Join(names, ", "))
		}
	}
	b.WriteString("Conditions:")
	for _, c := range p.Status.Conditions {
		fmt.Fprintf(&b, " %s=%s", c.Type, c.Status)
	}
	b.WriteString("\n")
	return b.String()
}

func stateString(s corev1.ContainerState) string {
	switch {
	case s.Waiting != nil:
		return "waiting (" + s.Waiting.Reason + ") " + s.Waiting.Message
	case s.Running != nil:
		return "running since " + s.Running.StartedAt.UTC().Format(time.RFC3339)
	case s.Terminated != nil:
		t := s.Terminated
		return fmt.Sprintf("terminated (%s) exit code %d at %s %s", t.Reason, t.ExitCode, t.FinishedAt.UTC().Format(time.RFC3339), strings.TrimSpace(t.Message))
	}
	return "unknown"
}

func resourceList(l corev1.ResourceList) string {
	if len(l) == 0 {
		return "none"
	}
	var parts []string
	for _, k := range sortedKeys(map[string]bool{"cpu": true, "memory": true}) {
		if q, ok := l[corev1.ResourceName(k)]; ok {
			parts = append(parts, k+":"+q.String())
		}
	}
	return strings.Join(parts, ",")
}

func probeTarget(p *corev1.Probe) string {
	switch {
	case p.HTTPGet != nil:
		return "http-get " + p.HTTPGet.Path + " port " + p.HTTPGet.Port.String()
	case p.TCPSocket != nil:
		return "tcp port " + p.TCPSocket.Port.String()
	case p.Exec != nil:
		return "exec"
	case p.GRPC != nil:
		return "grpc port " + strconv.Itoa(int(p.GRPC.Port))
	}
	return "unknown"
}

type eventArgs struct {
	Namespace    string `json:"namespace"`
	Kind         string `json:"kind"`
	Name         string `json:"name"`
	WarningsOnly *bool  `json:"warnings_only"`
}

func events(ctx context.Context, env *Env, args json.RawMessage) (string, error) {
	var a eventArgs
	if err := decode(args, &a); err != nil {
		return "", err
	}
	warnings := a.WarningsOnly == nil || *a.WarningsOnly
	return eventLines(ctx, env, a.Namespace, a.Kind, a.Name, warnings, 50), nil
}

func eventLines(ctx context.Context, env *Env, ns, kind, name string, warningsOnly bool, limit int) string {
	var sel []string
	if warningsOnly {
		sel = append(sel, "type=Warning")
	}
	if name != "" {
		sel = append(sel, "involvedObject.name="+name)
	}
	if kind != "" {
		sel = append(sel, "involvedObject.kind="+kind)
	}
	l, err := env.Clients.Kube.CoreV1().Events(ns).List(ctx, metav1.ListOptions{FieldSelector: strings.Join(sel, ",")})
	if err != nil {
		return "cannot list events: " + kube.Classify(err).Error()
	}
	items := l.Items
	slices.SortFunc(items, func(a, b corev1.Event) int { return aiops.EventTime(&b).Compare(aiops.EventTime(&a)) })
	if len(items) == 0 {
		return "no matching events in the last hour\n"
	}
	var b strings.Builder
	now := env.Now(ctx)
	for i := range items {
		e := &items[i]
		if i == limit {
			fmt.Fprintf(&b, "[%d older events not shown]\n", len(items)-limit)
			break
		}
		count := ""
		if e.Count > 1 {
			count = fmt.Sprintf(" (×%d)", e.Count)
		}
		fmt.Fprintf(&b, "%s ago %s %s %s/%s: %s%s\n", age(now, aiops.EventTime(e)), e.Type, e.Reason, e.InvolvedObject.Kind, e.InvolvedObject.Name,
			strings.Join(strings.Fields(e.Message), " "), count)
	}
	return b.String()
}

type logArgs struct {
	Namespace string `json:"namespace"`
	Pod       string `json:"pod"`
	Container string `json:"container"`
	Previous  bool   `json:"previous"`
	TailLines int64  `json:"tail_lines"`
}

func logs(ctx context.Context, env *Env, args json.RawMessage) (string, error) {
	var a logArgs
	if err := decode(args, &a); err != nil {
		return "", err
	}
	tail := a.TailLines
	if tail <= 0 {
		tail = 100
	}
	tail = min(tail, 500)
	p, err := env.Clients.Kube.CoreV1().Pods(a.Namespace).Get(ctx, a.Pod, metav1.GetOptions{})
	if err != nil {
		return "", kube.Classify(err)
	}
	container, note := a.Container, ""
	if container == "" {
		container = pickContainer(p)
		if len(p.Spec.Containers) > 1 {
			note = fmt.Sprintf("(container %s chosen; the pod also has: %s)\n", container, otherContainers(p, container))
		}
	}
	limit := int64(256 << 10)
	raw, err := env.Clients.Kube.CoreV1().Pods(a.Namespace).GetLogs(a.Pod, &corev1.PodLogOptions{
		Container: container, Previous: a.Previous, TailLines: &tail, LimitBytes: &limit,
	}).DoRaw(ctx)
	if err != nil {
		return "", kube.Classify(err)
	}
	if len(raw) == 0 {
		return note + "(no log output)", nil
	}
	return note + CollapseRepeats(string(raw)), nil
}

// pickContainer prefers a container that is restarting or not ready.
func pickContainer(p *corev1.Pod) string {
	for i := range p.Status.ContainerStatuses {
		if cs := &p.Status.ContainerStatuses[i]; !cs.Ready || cs.RestartCount > 0 {
			return cs.Name
		}
	}
	if len(p.Spec.Containers) > 0 {
		return p.Spec.Containers[0].Name
	}
	return ""
}

func otherContainers(p *corev1.Pod, chosen string) string {
	var out []string
	for i := range p.Spec.Containers {
		if name := p.Spec.Containers[i].Name; name != chosen {
			out = append(out, name)
		}
	}
	return strings.Join(out, ", ")
}

// CollapseRepeats folds runs of identical lines into one line with a count.
func CollapseRepeats(text string) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	var b strings.Builder
	for i := 0; i < len(lines); {
		j := i
		for j < len(lines) && lines[j] == lines[i] {
			j++
		}
		b.WriteString(lines[i])
		if n := j - i; n > 1 {
			fmt.Fprintf(&b, "  [repeated %d times]", n)
		}
		b.WriteByte('\n')
		i = j
	}
	return b.String()
}

func topology(ctx context.Context, env *Env, args json.RawMessage) (string, error) {
	var a objectArgs
	if err := decode(args, &a); err != nil {
		return "", err
	}
	s, err := env.Snapshot(ctx)
	if err != nil {
		return "", err
	}
	kind := canonicalKind(a.Kind)
	edges := aiops.Neighbors(s, aiops.ObjectRef{Kind: kind, Namespace: a.Namespace, Name: a.Name})
	if len(edges) == 0 {
		return fmt.Sprintf("no related objects found for %s %s/%s (check the kind, namespace and name)", kind, a.Namespace, a.Name), nil
	}
	var b strings.Builder
	for _, e := range edges {
		fmt.Fprintf(&b, "%s %s", e.Relation, e.Object)
		if e.Note != "" {
			fmt.Fprintf(&b, " (%s)", e.Note)
		}
		b.WriteByte('\n')
	}
	return b.String(), nil
}

func canonicalKind(k string) string {
	switch strings.ToLower(k) {
	case "pod", "pods", "po":
		return "Pod"
	case "deployment", "deployments", "deploy":
		return "Deployment"
	case "statefulset", "statefulsets", "sts":
		return "StatefulSet"
	case "daemonset", "daemonsets", "ds":
		return "DaemonSet"
	case "service", "services", "svc":
		return "Service"
	case "node", "nodes", "no":
		return "Node"
	}
	return k
}

type changesArgs struct {
	Minutes   int    `json:"minutes"`
	Namespace string `json:"namespace"`
}

func recentChanges(ctx context.Context, env *Env, args json.RawMessage) (string, error) {
	var a changesArgs
	if err := decode(args, &a); err != nil {
		return "", err
	}
	if a.Minutes <= 0 {
		a.Minutes = 120
	}
	s, err := env.Snapshot(ctx)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	now := s.At
	changes := aiops.Changes(s, now.Add(-time.Duration(a.Minutes)*time.Minute))
	for i := range changes {
		c := &changes[i]
		if a.Namespace != "" && c.Object.Namespace != a.Namespace {
			continue
		}
		fmt.Fprintf(&b, "%s ago [%s] %s\n", age(now, c.At), c.Kind, c.Summary)
		for _, d := range c.Details {
			fmt.Fprintf(&b, "    %s\n", d)
		}
	}
	if b.Len() == 0 {
		return fmt.Sprintf("no rollouts, scaling or syncs in the last %d minutes", a.Minutes), nil
	}
	return b.String(), nil
}

func listProblems(ctx context.Context, env *Env, _ json.RawMessage) (string, error) {
	problems := env.currentProblems()
	if problems == nil {
		s, err := env.Snapshot(ctx)
		if err != nil {
			return "", err
		}
		for _, g := range aiops.Correlate(aiops.Detect(s)) {
			problems = append(problems, aiops.Problem{Key: g.Key, Title: g.Title, Severity: g.Severity, Findings: g.Findings, Status: aiops.StatusOpen})
		}
	}
	if len(problems) == 0 {
		return "no problems detected: all workloads, services, routes and nodes look healthy", nil
	}
	return FormatProblems(problems), nil
}

// FormatProblems renders problems and their findings for a model.
func FormatProblems(problems []aiops.Problem) string {
	var b strings.Builder
	for i := range problems {
		p := &problems[i]
		id := ""
		if p.ID != "" {
			id = aiops.ShortID(p.ID) + " "
		}
		fmt.Fprintf(&b, "%s[%s, %s] %s\n", id, p.Severity, p.Status, p.Title)
		for j := range p.Findings {
			f := &p.Findings[j]
			fmt.Fprintf(&b, "  - %s on %s: %s\n", f.Rule, f.Object, f.Detail)
			for _, e := range f.Evidence {
				fmt.Fprintf(&b, "      event: %s\n", e)
			}
		}
	}
	return b.String()
}

// proxyGet sends a GET to the target's backend service through the API
// server (works on read-only targets).
func proxyGet(ctx context.Context, env *Env, b signals.Backend, path string, params map[string]string) ([]byte, string, error) {
	s, err := env.Snapshot(ctx)
	if err != nil {
		return nil, "", err
	}
	ep, ok := signals.Find(s.Services, b)
	if !ok {
		return nil, "", signals.NotFound(b)
	}
	body, err := (&signals.Client{Kube: env.Clients.Kube, Endpoint: ep}).Get(ctx, path, params)
	return body, ep.String(), err
}

type promArgs struct {
	Query   string `json:"query"`
	Minutes int    `json:"minutes"`
}

type promResponse struct {
	Status string `json:"status"`
	Error  string `json:"error"`
	Data   struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Metric map[string]string `json:"metric"`
			Value  []any             `json:"value"`
			Values [][]any           `json:"values"`
		} `json:"result"`
	} `json:"data"`
}

const maxSeries = 30

func promql(ctx context.Context, env *Env, args json.RawMessage) (string, error) {
	var a promArgs
	if err := decode(args, &a); err != nil {
		return "", err
	}
	params := map[string]string{"query": a.Query}
	path := "api/v1/query"
	if a.Minutes > 0 {
		end := env.Now(ctx)
		start := end.Add(-time.Duration(a.Minutes) * time.Minute)
		step := max(time.Duration(a.Minutes)*time.Minute/60, 15*time.Second)
		path = "api/v1/query_range"
		params["start"] = strconv.FormatInt(start.Unix(), 10)
		params["end"] = strconv.FormatInt(end.Unix(), 10)
		params["step"] = strconv.Itoa(int(step.Seconds()))
	}
	body, svc, err := proxyGet(ctx, env, signals.Prometheus, path, params)
	if err != nil {
		return "", err
	}
	var r promResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return "", fmt.Errorf("decoding the Prometheus response: %w", err)
	}
	if r.Status != "success" {
		return "", errdefs.Newf(errdefs.KindInvalidArgument, "Prometheus: %s", r.Error)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# %s from %s, %d series\n", r.Data.ResultType, svc, len(r.Data.Result))
	for i, s := range r.Data.Result {
		if i == maxSeries {
			fmt.Fprintf(&b, "[%d more series not shown; aggregate with sum/topk]\n", len(r.Data.Result)-maxSeries)
			break
		}
		b.WriteString(seriesName(s.Metric))
		if len(s.Value) == 2 {
			fmt.Fprintf(&b, " = %v\n", s.Value[1])
			continue
		}
		b.WriteString(" " + summarizeSeries(s.Values) + "\n")
	}
	return b.String(), nil
}

func seriesName(m map[string]string) string {
	name := m["__name__"]
	var labels []string
	for _, k := range sortedKeys(m) {
		if k != "__name__" {
			labels = append(labels, k+"="+strconv.Quote(m[k]))
		}
	}
	return name + "{" + strings.Join(labels, ",") + "}"
}

// summarizeSeries reduces a range series to statistics and a trend, which
// carries the signal in far fewer tokens than raw points.
func summarizeSeries(values [][]any) string {
	var xs []float64
	for _, v := range values {
		if len(v) == 2 {
			if s, ok := v[1].(string); ok {
				if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) {
					xs = append(xs, f)
				}
			}
		}
	}
	if len(xs) == 0 {
		return "(no samples)"
	}
	minV, maxV, sum := xs[0], xs[0], 0.0
	for _, x := range xs {
		minV, maxV, sum = math.Min(minV, x), math.Max(maxV, x), sum+x
	}
	first, last := xs[0], xs[len(xs)-1]
	trend := "flat"
	if span := maxV - minV; span > 0 {
		switch d := (last - first) / span; {
		case d > 0.3:
			trend = "rising"
		case d < -0.3:
			trend = "falling"
		}
	}
	return fmt.Sprintf("samples=%d min=%s max=%s avg=%s first=%s last=%s trend=%s", len(xs),
		num(minV), num(maxV), num(sum/float64(len(xs))), num(first), num(last), trend)
}

func num(f float64) string { return strconv.FormatFloat(f, 'g', 4, 64) }

type lokiArgs struct {
	Query   string `json:"query"`
	Minutes int    `json:"minutes"`
	Limit   int    `json:"limit"`
}

func logql(ctx context.Context, env *Env, args json.RawMessage) (string, error) {
	var a lokiArgs
	if err := decode(args, &a); err != nil {
		return "", err
	}
	if a.Minutes <= 0 {
		a.Minutes = 30
	}
	if a.Limit <= 0 {
		a.Limit = 100
	}
	a.Limit = min(a.Limit, 500)
	end := env.Now(ctx)
	params := map[string]string{
		"query": a.Query, "limit": strconv.Itoa(a.Limit), "direction": "backward",
		"start": strconv.FormatInt(end.Add(-time.Duration(a.Minutes)*time.Minute).UnixNano(), 10), "end": strconv.FormatInt(end.UnixNano(), 10),
	}
	body, svc, err := proxyGet(ctx, env, signals.Loki, "loki/api/v1/query_range", params)
	if err != nil {
		return "", err
	}
	var r struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Stream map[string]string `json:"stream"`
				Values [][2]string       `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return "", fmt.Errorf("decoding the Loki response: %w", err)
	}
	type line struct {
		ts   int64
		text string
	}
	var lines []line
	for _, s := range r.Data.Result {
		src := cmp.Or(s.Stream["pod"], s.Stream["k8s_pod_name"], s.Stream["app"], s.Stream["service_name"])
		for _, v := range s.Values {
			ts, _ := strconv.ParseInt(v[0], 10, 64)
			lines = append(lines, line{ts, src + ": " + strings.TrimSpace(v[1])})
		}
	}
	if len(lines) == 0 {
		msg := fmt.Sprintf("no log lines matched in the last %d minutes (Loki %s)", a.Minutes, svc)
		if labels := lokiLabels(ctx, env, params["start"], params["end"]); len(labels) > 0 {
			msg += "; its streams have the labels " + strings.Join(labels, ", ")
		}
		return msg, nil
	}
	slices.SortFunc(lines, func(a, b line) int { return int(a.ts - b.ts) })
	texts := make([]string, 0, len(lines))
	for _, l := range lines {
		texts = append(texts, time.Unix(0, l.ts).UTC().Format("15:04:05")+" "+l.text)
	}
	return fmt.Sprintf("# %d lines from Loki %s\n", len(lines), svc) + CollapseRepeats(strings.Join(texts, "\n")), nil
}

// lokiLabels returns the label names of a Loki's streams in a time range,
// so that a query that matched nothing can be corrected; nil if unknown.
func lokiLabels(ctx context.Context, env *Env, start, end string) []string {
	body, _, err := proxyGet(ctx, env, signals.Loki, "loki/api/v1/labels", map[string]string{"start": start, "end": end})
	if err != nil {
		return nil
	}
	var r struct {
		Data []string `json:"data"`
	}
	if json.Unmarshal(body, &r) != nil {
		return nil
	}
	labels := slices.DeleteFunc(r.Data, func(l string) bool { return strings.HasPrefix(l, "__") })
	return labels[:min(len(labels), 40)]
}

func searchRunbooks(_ context.Context, _ *Env, args json.RawMessage) (string, error) {
	var a struct {
		Query string `json:"query"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	hits := Runbooks().Search(a.Query, 3)
	if len(hits) == 0 {
		return "no runbook matches; try a rule name such as crashloop, oomkilled or image-pull", nil
	}
	var b strings.Builder
	for _, h := range hits {
		fmt.Fprintf(&b, "## %s (runbook %s)\n%s\n", h.Title, h.ID, h.Body)
	}
	return b.String(), nil
}

func age(now, t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return strconv.Itoa(int(d.Seconds())) + "s"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d.Hours())) + "h"
	default:
		return strconv.Itoa(int(d.Hours()/24)) + "d"
	}
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

type logPatternArgs struct {
	Namespace  string `json:"namespace"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Minutes    int    `json:"minutes"`
	ErrorsOnly bool   `json:"errors_only"`
}

const maxPatterns = 25

func logPatterns(ctx context.Context, env *Env, args json.RawMessage) (string, error) {
	var a logPatternArgs
	if err := decode(args, &a); err != nil {
		return "", err
	}
	if a.Minutes <= 0 {
		a.Minutes = 60
	}
	a.Minutes = min(a.Minutes, 24*60)
	s, err := env.Snapshot(ctx)
	if err != nil {
		return "", err
	}
	ref, err := findWorkload(s, a.Namespace, a.Name, a.Kind)
	if err != nil {
		return "", err
	}
	rep, err := aiops.MineLogs(ctx, signals.KubeLogs{Kube: env.Clients.Kube}, s, ref, aiops.LogOptions{Since: time.Duration(a.Minutes) * time.Minute})
	if err != nil {
		return "", err
	}
	var b strings.Builder
	revs := ""
	if len(rep.Revisions) > 1 || (len(rep.Revisions) == 1 && rep.Revisions[0] != "") {
		revs = " (" + strings.Join(rep.Revisions, ", ") + ")"
	}
	fmt.Fprintf(&b, "# %s: %d lines from %d pods%s in the last %dm → %d templates\n", ref, rep.Lines, len(rep.Pods), revs, a.Minutes, len(rep.Patterns))
	shown := 0
	for _, p := range rep.Patterns {
		if a.ErrorsOnly && !p.Error {
			continue
		}
		if shown == maxPatterns {
			fmt.Fprintf(&b, "[more templates not shown; use errors_only or logs for detail]\n")
			break
		}
		shown++
		var tags []string
		if p.New {
			tags = append(tags, "NEW in "+rep.Newest())
		}
		if p.Error {
			tags = append(tags, "error")
		}
		label := fmt.Sprintf("×%d", p.Count)
		if len(tags) > 0 {
			label = strings.Join(tags, ", ") + " " + label
		}
		if len(rep.Revisions) > 1 {
			var parts []string
			for _, r := range rep.Revisions {
				if n := p.ByRev[r]; n > 0 {
					parts = append(parts, fmt.Sprintf("%s: %d", r, n))
				}
			}
			label += " (" + strings.Join(parts, ", ") + ")"
		}
		if !p.First.IsZero() {
			label += fmt.Sprintf(" first %s last %s", p.First.Format("15:04:05"), p.Last.Format("15:04:05"))
		}
		fmt.Fprintf(&b, "%s\n  %s\n", label, p.Template)
		if p.Sample != p.Template {
			fmt.Fprintf(&b, "  e.g. %s\n", truncateString(p.Sample, 240))
		}
	}
	if rep.Lines == 0 {
		b.WriteString("(no log lines in the window)\n")
	}
	for _, w := range rep.Warnings {
		fmt.Fprintf(&b, "warning: %s\n", w)
	}
	return b.String(), nil
}

// findWorkload resolves a name to a workload or pod in the snapshot.
func findWorkload(s *aiops.Snapshot, ns, name, kind string) (aiops.ObjectRef, error) {
	has := map[string]bool{}
	for i := range s.Deployments {
		if d := &s.Deployments[i]; d.Namespace == ns && d.Name == name {
			has["Deployment"] = true
		}
	}
	for i := range s.StatefulSets {
		if d := &s.StatefulSets[i]; d.Namespace == ns && d.Name == name {
			has["StatefulSet"] = true
		}
	}
	for i := range s.DaemonSets {
		if d := &s.DaemonSets[i]; d.Namespace == ns && d.Name == name {
			has["DaemonSet"] = true
		}
	}
	for i := range s.Pods {
		if p := &s.Pods[i]; p.Namespace == ns && p.Name == name {
			has["Pod"] = true
		}
	}
	for _, k := range []string{"Deployment", "StatefulSet", "DaemonSet", "Pod"} {
		if has[k] && (kind == "" || strings.EqualFold(kind, k)) {
			return aiops.ObjectRef{Kind: k, Namespace: ns, Name: name}, nil
		}
	}
	return aiops.ObjectRef{}, errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "no workload or pod %s/%s", ns, name),
		"find names with the list tool, e.g. kind=deployment")
}
