package aiops

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
)

// Severity ranks findings and problems.
type Severity string

// Severities.
const (
	SeverityCritical Severity = "critical"
	SeverityWarning  Severity = "warning"
	SeverityInfo     Severity = "info"
)

// Rank orders severities: critical > warning > info.
func (s Severity) Rank() int {
	switch s {
	case SeverityCritical:
		return 3
	case SeverityWarning:
		return 2
	default:
		return 1
	}
}

// ObjectRef names a Kubernetes object.
type ObjectRef struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

func (o ObjectRef) String() string {
	if o.Namespace == "" {
		return o.Kind + "/" + o.Name
	}
	return o.Kind + " " + o.Namespace + "/" + o.Name
}

// Finding is one detected issue with the facts behind it.
type Finding struct {
	Rule     string    `json:"rule"`
	Severity Severity  `json:"severity"`
	Title    string    `json:"title"`
	Detail   string    `json:"detail"`
	Object   ObjectRef `json:"object"`
	// Workload is the controller that owns Object (or Object itself); it is
	// how findings are grouped into problems.
	Workload ObjectRef `json:"workload"`
	Since    time.Time `json:"since"`
	Evidence []string  `json:"evidence,omitempty"`
}

// Key identifies a finding across scans.
func (f Finding) Key() string { return f.Rule + "|" + f.Object.String() }

// Detection rules.
const (
	RuleCrashLoop        = "crashloop"
	RuleOOMKilled        = "oomkilled"
	RuleImagePull        = "image-pull"
	RuleContainerConfig  = "container-config"
	RuleUnschedulable    = "unschedulable"
	RuleNotReady         = "not-ready"
	RuleEvicted          = "evicted"
	RuleMountFailed      = "mount-failed"
	RuleWorkloadDown     = "workload-down"
	RulePodsRejected     = "pods-rejected"
	RuleRolloutStuck     = "rollout-stuck"
	RuleJobFailed        = "job-failed"
	RuleNoEndpoints      = "no-endpoints"
	RulePVCPending       = "pvc-pending"
	RuleNodeNotReady     = "node-not-ready"
	RuleNodePressure     = "node-pressure"
	RuleRouteNotAccepted = "route-not-accepted"
	RuleRouteUnresolved  = "route-backend-unresolved"
	RuleCertNotReady     = "certificate-not-ready"
	RuleArgoDegraded     = "argocd-degraded"
	RuleArgoOutOfSync    = "argocd-out-of-sync"
	RuleRolloutDegraded  = "rollout-degraded"
)

// Grace periods before transient states count as problems.
const (
	startupGrace  = 2 * time.Minute
	notReadyGrace = 3 * time.Minute
	outOfSyncWait = 5 * time.Minute
	jobWindow     = 6 * time.Hour
)

// Detect runs every rule over a snapshot. Results are sorted by severity,
// then object.
func Detect(s *Snapshot) []Finding {
	x := newIndex(s)
	out := make([]Finding, 0, len(s.Pods))
	for i := range s.Pods {
		out = append(out, x.podFindings(&s.Pods[i])...)
	}
	out = append(out, x.workloadFindings()...)
	out = append(out, x.admissionFindings()...)
	out = append(out, x.serviceFindings()...)
	out = append(out, x.pvcFindings()...)
	out = append(out, x.nodeFindings()...)
	out = append(out, x.customFindings()...)
	slices.SortStableFunc(out, func(a, b Finding) int {
		if d := b.Severity.Rank() - a.Severity.Rank(); d != 0 {
			return d
		}
		return strings.Compare(a.Key(), b.Key())
	})
	return out
}

type index struct {
	s        *Snapshot
	rsOwner  map[string]ObjectRef // ns/replicaset -> owning Deployment
	jobOwner map[string]ObjectRef // ns/job -> owning CronJob
	events   map[string][]*corev1.Event
	slices   map[string][]int // ns/service -> indexes into EndpointSlices
}

func key(ns, name string) string { return ns + "/" + name }

func newIndex(s *Snapshot) *index {
	x := &index{s: s, rsOwner: map[string]ObjectRef{}, jobOwner: map[string]ObjectRef{}, events: map[string][]*corev1.Event{}, slices: map[string][]int{}}
	for i := range s.ReplicaSets {
		rs := &s.ReplicaSets[i]
		if o := metav1.GetControllerOf(rs); o != nil && o.Kind == "Deployment" {
			x.rsOwner[key(rs.Namespace, rs.Name)] = ObjectRef{Kind: "Deployment", Namespace: rs.Namespace, Name: o.Name}
		}
	}
	for i := range s.Jobs {
		j := &s.Jobs[i]
		if o := metav1.GetControllerOf(j); o != nil && o.Kind == "CronJob" {
			x.jobOwner[key(j.Namespace, j.Name)] = ObjectRef{Kind: "CronJob", Namespace: j.Namespace, Name: o.Name}
		}
	}
	for i := range s.Events {
		e := &s.Events[i]
		k := e.InvolvedObject.Kind + "/" + key(e.InvolvedObject.Namespace, e.InvolvedObject.Name)
		x.events[k] = append(x.events[k], e)
	}
	for k := range x.events {
		slices.SortFunc(x.events[k], func(a, b *corev1.Event) int { return EventTime(b).Compare(EventTime(a)) })
	}
	for i := range s.EndpointSlices {
		es := &s.EndpointSlices[i]
		if svc := es.Labels["kubernetes.io/service-name"]; svc != "" {
			x.slices[key(es.Namespace, svc)] = append(x.slices[key(es.Namespace, svc)], i)
		}
	}
	return x
}

// WorkloadOf returns the top-level controller of a pod.
func (x *index) workloadOf(p *corev1.Pod) ObjectRef {
	o := metav1.GetControllerOf(p)
	if o == nil {
		return ObjectRef{Kind: "Pod", Namespace: p.Namespace, Name: p.Name}
	}
	switch o.Kind {
	case "ReplicaSet":
		if d, ok := x.rsOwner[key(p.Namespace, o.Name)]; ok {
			return d
		}
	case "Job":
		if c, ok := x.jobOwner[key(p.Namespace, o.Name)]; ok {
			return c
		}
	}
	return ObjectRef{Kind: o.Kind, Namespace: p.Namespace, Name: o.Name}
}

// evidence summarizes an object's most recent warning events.
func (x *index) evidence(kind, ns, name string, limit int) []string {
	var out []string
	for _, e := range x.events[kind+"/"+key(ns, name)] {
		if len(out) == limit {
			break
		}
		line := e.Reason + ": " + eventMessage(e)
		if e.Count > 1 {
			line = fmt.Sprintf("%s (×%d)", line, e.Count)
		}
		out = append(out, line)
	}
	return out
}

func (x *index) hasEvent(kind, ns, name, reason, contains string) bool {
	for _, e := range x.events[kind+"/"+key(ns, name)] {
		if e.Reason == reason && strings.Contains(e.Message, contains) {
			return true
		}
	}
	return false
}

func (x *index) podFindings(p *corev1.Pod) []Finding {
	ref := ObjectRef{Kind: "Pod", Namespace: p.Namespace, Name: p.Name}
	wl := x.workloadOf(p)
	ev := x.evidence("Pod", p.Namespace, p.Name, 4)
	finding := func(rule string, sev Severity, since time.Time, title, detail string) Finding {
		return Finding{Rule: rule, Severity: sev, Title: title, Detail: detail, Object: ref, Workload: wl, Since: since, Evidence: ev}
	}
	var out []Finding
	statuses := slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses)
	for i := range statuses {
		cs := &statuses[i]
		last := cs.LastTerminationState.Terminated
		if w := cs.State.Waiting; w != nil {
			switch w.Reason {
			case "CrashLoopBackOff":
				if last != nil && last.Reason == "OOMKilled" {
					out = append(out, finding(RuleOOMKilled, SeverityCritical, last.FinishedAt.Time,
						fmt.Sprintf("%s keeps running out of memory", wl), x.oomDetail(p, cs)))
					continue
				}
				detail := fmt.Sprintf("Container %q has restarted %d times.", cs.Name, cs.RestartCount)
				since := p.CreationTimestamp.Time
				if last != nil {
					detail += fmt.Sprintf(" It last exited with code %d%s%s.", last.ExitCode, exitMeaning(last.ExitCode), reasonSuffix(last.Reason))
					if m := oneLine(last.Message); m != "" {
						detail += " Termination message: " + truncate(m, 200)
					}
					since = last.FinishedAt.Time
				}
				if x.hasEvent("Pod", p.Namespace, p.Name, "Unhealthy", "Liveness probe failed") {
					detail += " The kubelet restarted it after failed liveness probes."
				}
				out = append(out, finding(RuleCrashLoop, SeverityCritical, since, fmt.Sprintf("%s is crash-looping", wl), detail))
			case "ErrImagePull", "ImagePullBackOff", "InvalidImageName", "ErrImageNeverPull":
				out = append(out, finding(RuleImagePull, SeverityCritical, p.CreationTimestamp.Time,
					fmt.Sprintf("%s cannot pull image %s", wl, cs.Image), imagePullDetail(cs.Image, w.Message)))
			case "CreateContainerConfigError", "CreateContainerError", "RunContainerError":
				out = append(out, finding(RuleContainerConfig, SeverityCritical, p.CreationTimestamp.Time,
					fmt.Sprintf("%s cannot start container %s", wl, cs.Name), fmt.Sprintf("%s: %s", w.Reason, oneLine(w.Message))))
			}
		} else if t := cs.State.Terminated; t != nil && t.ExitCode != 0 && cs.RestartCount >= 2 {
			// Between restarts the container shows as terminated (kubectl
			// prints "Error" or "OOMKilled") rather than CrashLoopBackOff.
			if t.Reason == "OOMKilled" {
				out = append(out, finding(RuleOOMKilled, SeverityCritical, t.FinishedAt.Time,
					fmt.Sprintf("%s keeps running out of memory", wl), x.oomDetail(p, cs)))
				continue
			}
			detail := fmt.Sprintf("Container %q has restarted %d times. It exited with code %d%s%s.", cs.Name, cs.RestartCount, t.ExitCode, exitMeaning(t.ExitCode), reasonSuffix(t.Reason))
			if m := oneLine(t.Message); m != "" {
				detail += " Termination message: " + truncate(m, 200)
			}
			out = append(out, finding(RuleCrashLoop, SeverityCritical, t.FinishedAt.Time, fmt.Sprintf("%s is crash-looping", wl), detail))
		} else if last != nil && last.Reason == "OOMKilled" && cs.RestartCount > 0 && x.s.At.Sub(last.FinishedAt.Time) < EventWindow {
			out = append(out, finding(RuleOOMKilled, SeverityWarning, last.FinishedAt.Time,
				fmt.Sprintf("%s was OOM-killed", wl), x.oomDetail(p, cs)))
		}
	}
	if len(out) > 0 {
		return out
	}

	switch p.Status.Phase {
	case corev1.PodPending:
		if c := podCondition(p, corev1.PodScheduled); c != nil && c.Status == corev1.ConditionFalse && c.Reason == "Unschedulable" &&
			x.s.At.Sub(c.LastTransitionTime.Time) > startupGrace {
			return []Finding{finding(RuleUnschedulable, SeverityCritical, c.LastTransitionTime.Time,
				fmt.Sprintf("%s cannot be scheduled", wl), oneLine(c.Message))}
		}
		if x.hasEvent("Pod", p.Namespace, p.Name, "FailedMount", "") && x.s.At.Sub(p.CreationTimestamp.Time) > startupGrace {
			return []Finding{finding(RuleMountFailed, SeverityCritical, p.CreationTimestamp.Time,
				fmt.Sprintf("%s cannot mount its volumes", wl), "The pod is stuck in Pending because a volume cannot be mounted; see the events.")}
		}
	case corev1.PodRunning:
		if c := podCondition(p, corev1.PodReady); c != nil && c.Status == corev1.ConditionFalse &&
			x.s.At.Sub(c.LastTransitionTime.Time) > notReadyGrace {
			detail := "The pod is running but has not been ready for " + humanDuration(x.s.At.Sub(c.LastTransitionTime.Time)) + "."
			if x.hasEvent("Pod", p.Namespace, p.Name, "Unhealthy", "Readiness probe failed") {
				detail += " Its readiness probe is failing."
			}
			return []Finding{finding(RuleNotReady, SeverityWarning, c.LastTransitionTime.Time, fmt.Sprintf("%s is not ready", wl), detail)}
		}
	case corev1.PodFailed:
		if p.Status.Reason == "Evicted" && x.s.At.Sub(p.CreationTimestamp.Time) < jobWindow {
			return []Finding{finding(RuleEvicted, SeverityWarning, p.CreationTimestamp.Time, fmt.Sprintf("%s had a pod evicted", wl), oneLine(p.Status.Message))}
		}
	default: // succeeded and unknown pods need no finding
	}
	return nil
}

func (x *index) oomDetail(p *corev1.Pod, cs *corev1.ContainerStatus) string {
	limit := "no memory limit"
	for i := range p.Spec.Containers {
		if c := &p.Spec.Containers[i]; c.Name == cs.Name {
			if q, ok := c.Resources.Limits[corev1.ResourceMemory]; ok {
				limit = "a memory limit of " + q.String()
			}
		}
	}
	return fmt.Sprintf("Container %q was killed for exceeding %s (restarted %d times).", cs.Name, limit, cs.RestartCount)
}

func (x *index) workloadFindings() []Finding {
	var out []Finding
	at := x.s.At
	for i := range x.s.Deployments {
		d := &x.s.Deployments[i]
		ref := ObjectRef{Kind: "Deployment", Namespace: d.Namespace, Name: d.Name}
		desired := replicas(d.Spec.Replicas)
		if c := deploymentCondition(d, appsv1.DeploymentAvailable); desired > 0 && d.Status.AvailableReplicas == 0 && c != nil &&
			c.Status == corev1.ConditionFalse && at.Sub(c.LastTransitionTime.Time) > startupGrace {
			out = append(out, Finding{
				Rule: RuleWorkloadDown, Severity: SeverityCritical, Object: ref, Workload: ref, Since: c.LastTransitionTime.Time,
				Title: fmt.Sprintf("%s has no available replicas", ref), Detail: fmt.Sprintf("0 of %d replicas are available.", desired),
			})
		}
		if c := deploymentCondition(d, appsv1.DeploymentProgressing); c != nil && c.Status == corev1.ConditionFalse && c.Reason == "ProgressDeadlineExceeded" {
			out = append(out, Finding{
				Rule: RuleRolloutStuck, Severity: SeverityWarning, Object: ref, Workload: ref, Since: c.LastTransitionTime.Time,
				Title: fmt.Sprintf("%s rollout is stuck", ref), Detail: oneLine(c.Message),
			})
		}
	}
	for i := range x.s.StatefulSets {
		ss := &x.s.StatefulSets[i]
		ref := ObjectRef{Kind: "StatefulSet", Namespace: ss.Namespace, Name: ss.Name}
		if desired := replicas(ss.Spec.Replicas); desired > 0 && ss.Status.ReadyReplicas == 0 && at.Sub(ss.CreationTimestamp.Time) > startupGrace {
			out = append(out, Finding{
				Rule: RuleWorkloadDown, Severity: SeverityCritical, Object: ref, Workload: ref, Since: ss.CreationTimestamp.Time,
				Title: fmt.Sprintf("%s has no ready replicas", ref), Detail: fmt.Sprintf("0 of %d replicas are ready.", desired),
			})
		}
	}
	for i := range x.s.DaemonSets {
		ds := &x.s.DaemonSets[i]
		ref := ObjectRef{Kind: "DaemonSet", Namespace: ds.Namespace, Name: ds.Name}
		if ds.Status.DesiredNumberScheduled > 0 && ds.Status.NumberAvailable == 0 && at.Sub(ds.CreationTimestamp.Time) > startupGrace {
			out = append(out, Finding{
				Rule: RuleWorkloadDown, Severity: SeverityCritical, Object: ref, Workload: ref, Since: ds.CreationTimestamp.Time,
				Title: fmt.Sprintf("%s has no available pods", ref), Detail: fmt.Sprintf("0 of %d pods are available.", ds.Status.DesiredNumberScheduled),
			})
		}
	}
	for i := range x.s.Jobs {
		j := &x.s.Jobs[i]
		for _, c := range j.Status.Conditions {
			if c.Type == "Failed" && c.Status == corev1.ConditionTrue && at.Sub(c.LastTransitionTime.Time) < jobWindow {
				ref := ObjectRef{Kind: "Job", Namespace: j.Namespace, Name: j.Name}
				wl := ref
				if cj, ok := x.jobOwner[key(j.Namespace, j.Name)]; ok {
					wl = cj
				}
				out = append(out, Finding{
					Rule: RuleJobFailed, Severity: SeverityWarning, Object: ref, Workload: wl, Since: c.LastTransitionTime.Time,
					Title: fmt.Sprintf("%s failed", ref), Detail: strings.TrimSpace(c.Reason + ": " + oneLine(c.Message)),
				})
			}
		}
	}
	return out
}

// admissionFindings reports controllers whose pods are rejected when they are
// created: by security context constraints, Pod Security, quotas or admission
// policies. The workload just looks down; the reason is only in the
// controller's FailedCreate events.
func (x *index) admissionFindings() []Finding {
	var out []Finding
	report := func(kind string, meta *metav1.ObjectMeta, missing bool, wl ObjectRef) {
		if !missing {
			return
		}
		e := x.latestEvent(kind, meta.Namespace, meta.Name, "FailedCreate")
		if e == nil {
			return
		}
		ref := ObjectRef{Kind: kind, Namespace: meta.Namespace, Name: meta.Name}
		if wl.Kind == "" {
			wl = ref
		}
		since := e.FirstTimestamp.Time
		if since.IsZero() {
			since = EventTime(e)
		}
		msg := eventMessage(e)
		out = append(out, Finding{
			Rule: RulePodsRejected, Severity: SeverityCritical, Object: ref, Workload: wl, Since: since,
			Title:    fmt.Sprintf("%s cannot create pods", wl),
			Detail:   "Its pods are rejected when they are created: " + truncate(msg, 400) + admissionHint(msg),
			Evidence: x.evidence(kind, meta.Namespace, meta.Name, 3),
		})
	}
	for i := range x.s.ReplicaSets {
		rs := &x.s.ReplicaSets[i]
		report("ReplicaSet", &rs.ObjectMeta, replicas(rs.Spec.Replicas) > rs.Status.Replicas, x.rsOwner[key(rs.Namespace, rs.Name)])
	}
	for i := range x.s.StatefulSets {
		ss := &x.s.StatefulSets[i]
		report("StatefulSet", &ss.ObjectMeta, replicas(ss.Spec.Replicas) > ss.Status.Replicas, ObjectRef{})
	}
	for i := range x.s.DaemonSets {
		ds := &x.s.DaemonSets[i]
		report("DaemonSet", &ds.ObjectMeta, ds.Status.CurrentNumberScheduled < ds.Status.DesiredNumberScheduled, ObjectRef{})
	}
	for i := range x.s.Jobs {
		j := &x.s.Jobs[i]
		report("Job", &j.ObjectMeta, j.Status.Active == 0 && j.Status.CompletionTime == nil && !jobFailed(j), x.jobOwner[key(j.Namespace, j.Name)])
	}
	return out
}

// eventMessage returns an event's message on one line, without the prefix
// the event recorder adds when it aggregates similar events.
func eventMessage(e *corev1.Event) string {
	return strings.TrimPrefix(oneLine(e.Message), "(combined from similar events): ")
}

// latestEvent returns an object's newest event with reason, or nil.
func (x *index) latestEvent(kind, ns, name, reason string) *corev1.Event {
	for _, e := range x.events[kind+"/"+key(ns, name)] {
		if e.Reason == reason {
			return e
		}
	}
	return nil
}

func jobFailed(j *batchv1.Job) bool {
	for _, c := range j.Status.Conditions {
		if c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// admissionHint explains common reasons for rejected pods.
func admissionHint(msg string) string {
	switch {
	case strings.Contains(msg, "'hangar-scc'"):
		return " The namespace emulates OpenShift security context constraints (label hangar.dev/scc): let the pod run as the" +
			" UID the namespace assigns rather than root or a fixed UID, or grant anyuid to its service account with the" +
			" namespace annotation hangar.dev/scc-anyuid."
	case strings.Contains(msg, "security context constraint"):
		return " OpenShift's security context constraints reject the pod: let it run as the UID the project assigns rather" +
			" than root or a fixed UID, or grant a broader SCC with 'oc adm policy add-scc-to-user <scc> -z <serviceaccount>'."
	case strings.Contains(msg, "violates PodSecurity"):
		return " The namespace enforces a Pod Security level (label pod-security.kubernetes.io/enforce); set the" +
			" securityContext fields the message lists."
	case strings.Contains(msg, "exceeded quota"):
		return " A ResourceQuota in the namespace is used up; raise it or lower the pods' requests."
	}
	return ""
}

func (x *index) serviceFindings() []Finding {
	var out []Finding
	for i := range x.s.Services {
		svc := &x.s.Services[i]
		if svc.Spec.Type == corev1.ServiceTypeExternalName || len(svc.Spec.Selector) == 0 || x.s.At.Sub(svc.CreationTimestamp.Time) < startupGrace {
			continue
		}
		ready := 0
		for _, j := range x.slices[key(svc.Namespace, svc.Name)] {
			for _, ep := range x.s.EndpointSlices[j].Endpoints {
				if ep.Conditions.Ready == nil || *ep.Conditions.Ready {
					ready++
				}
			}
		}
		if ready > 0 {
			continue
		}
		matching := x.podsSelectedBy(svc.Namespace, svc.Spec.Selector)
		if emptyByDesign(svc, len(matching)) {
			continue
		}
		ref := ObjectRef{Kind: "Service", Namespace: svc.Namespace, Name: svc.Name}
		wl := ref
		detail := fmt.Sprintf("No pod matches the selector %s, so the Service routes traffic nowhere. Check the labels.", labels.Set(svc.Spec.Selector))
		if len(matching) > 0 {
			wl = x.workloadOf(matching[0])
			detail = fmt.Sprintf("%d pod(s) match the selector %s but none is ready.", len(matching), labels.Set(svc.Spec.Selector))
		}
		out = append(out, Finding{
			Rule: RuleNoEndpoints, Severity: SeverityWarning, Object: ref, Workload: wl, Since: svc.CreationTimestamp.Time,
			Title: fmt.Sprintf("%s has no ready endpoints", ref), Detail: detail,
		})
	}
	return out
}

// emptyByDesign reports Services that operators leave without endpoints on
// purpose: Knative's Services of a revision, empty while it is scaled to zero
// (its pods, when it has any, are checked by the pod rules), and
// CloudNativePG's replica Service of a cluster that has no replicas.
func emptyByDesign(svc *corev1.Service, matching int) bool {
	if _, ok := svc.Labels["networking.internal.knative.dev/serverlessservice"]; ok {
		return true
	}
	sel := svc.Spec.Selector
	replicaOnly := sel["cnpg.io/instanceRole"] == "replica" || sel["role"] == "replica"
	return matching == 0 && replicaOnly && sel["cnpg.io/cluster"] != ""
}

func (x *index) podsSelectedBy(ns string, selector map[string]string) []*corev1.Pod {
	sel := labels.SelectorFromSet(selector)
	var out []*corev1.Pod
	for i := range x.s.Pods {
		p := &x.s.Pods[i]
		if p.Namespace == ns && p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed && sel.Matches(labels.Set(p.Labels)) {
			out = append(out, p)
		}
	}
	return out
}

func (x *index) pvcFindings() []Finding {
	var out []Finding
	for i := range x.s.PVCs {
		c := &x.s.PVCs[i]
		if c.Status.Phase != corev1.ClaimPending || x.s.At.Sub(c.CreationTimestamp.Time) < startupGrace ||
			x.hasEvent("PersistentVolumeClaim", c.Namespace, c.Name, "WaitForFirstConsumer", "") {
			continue
		}
		ref := ObjectRef{Kind: "PersistentVolumeClaim", Namespace: c.Namespace, Name: c.Name}
		class := "the default storage class"
		if c.Spec.StorageClassName != nil {
			class = "storage class " + strconv.Quote(*c.Spec.StorageClassName)
		}
		out = append(out, Finding{
			Rule: RulePVCPending, Severity: SeverityWarning, Object: ref, Workload: ref, Since: c.CreationTimestamp.Time,
			Title: fmt.Sprintf("%s is not bound", ref), Detail: "The claim is pending with " + class + ".",
			Evidence: x.evidence("PersistentVolumeClaim", c.Namespace, c.Name, 3),
		})
	}
	return out
}

func (x *index) nodeFindings() []Finding {
	var out []Finding
	for i := range x.s.Nodes {
		n := &x.s.Nodes[i]
		ref := ObjectRef{Kind: "Node", Name: n.Name}
		for _, c := range n.Status.Conditions {
			switch {
			case c.Type == corev1.NodeReady && c.Status != corev1.ConditionTrue && x.s.At.Sub(c.LastTransitionTime.Time) > time.Minute:
				out = append(out, Finding{
					Rule: RuleNodeNotReady, Severity: SeverityCritical, Object: ref, Workload: ref, Since: c.LastTransitionTime.Time,
					Title: fmt.Sprintf("Node %s is not ready", n.Name), Detail: oneLine(c.Reason + ": " + c.Message),
				})
			case (c.Type == corev1.NodeMemoryPressure || c.Type == corev1.NodeDiskPressure || c.Type == corev1.NodePIDPressure) && c.Status == corev1.ConditionTrue:
				out = append(out, Finding{
					Rule: RuleNodePressure, Severity: SeverityWarning, Object: ref, Workload: ref, Since: c.LastTransitionTime.Time,
					Title: fmt.Sprintf("Node %s has %s", n.Name, c.Type), Detail: oneLine(c.Message),
				})
			}
		}
	}
	return out
}

func (x *index) customFindings() []Finding {
	var out []Finding
	at := x.s.At
	for _, r := range x.s.Custom["HTTPRoute"] {
		ref := ObjectRef{Kind: "HTTPRoute", Namespace: r.GetNamespace(), Name: r.GetName()}
		parents, _, _ := unstructured.NestedSlice(r.Object, "status", "parents")
		for _, p := range parents {
			pm, _ := p.(map[string]any)
			conds, _, _ := unstructured.NestedSlice(pm, "conditions")
			for _, c := range conds {
				cm, _ := c.(map[string]any)
				typ, status, msg := str(cm, "type"), str(cm, "status"), oneLine(str(cm, "message"))
				switch {
				case typ == "Accepted" && status == "False":
					out = append(out, Finding{
						Rule: RuleRouteNotAccepted, Severity: SeverityWarning, Object: ref, Workload: ref, Since: condTime(cm),
						Title: fmt.Sprintf("%s is not accepted by its gateway", ref), Detail: msg,
					})
				case typ == "ResolvedRefs" && status == "False":
					out = append(out, Finding{
						Rule: RuleRouteUnresolved, Severity: SeverityWarning, Object: ref, Workload: x.routeWorkload(&r, ref), Since: condTime(cm),
						Title: fmt.Sprintf("%s points at a backend that does not resolve", ref), Detail: msg,
					})
				}
			}
		}
	}
	for _, c := range x.s.Custom["Certificate"] {
		ref := ObjectRef{Kind: "Certificate", Namespace: c.GetNamespace(), Name: c.GetName()}
		if cm := findCondition(c.Object, "Ready"); cm != nil && str(cm, "status") == "False" && at.Sub(condTime(cm)) > startupGrace {
			out = append(out, Finding{
				Rule: RuleCertNotReady, Severity: SeverityWarning, Object: ref, Workload: ref, Since: condTime(cm),
				Title: fmt.Sprintf("%s is not ready", ref), Detail: oneLine(str(cm, "reason") + ": " + str(cm, "message")),
			})
		}
	}
	for _, a := range x.s.Custom["Application"] {
		ref := ObjectRef{Kind: "Application", Namespace: a.GetNamespace(), Name: a.GetName()}
		health, _, _ := unstructured.NestedString(a.Object, "status", "health", "status")
		healthMsg, _, _ := unstructured.NestedString(a.Object, "status", "health", "message")
		sync, _, _ := unstructured.NestedString(a.Object, "status", "sync", "status")
		var evidence []string
		conds, _, _ := unstructured.NestedSlice(a.Object, "status", "conditions")
		for _, c := range conds {
			if cm, ok := c.(map[string]any); ok {
				evidence = append(evidence, str(cm, "type")+": "+oneLine(str(cm, "message")))
			}
		}
		switch health {
		case "Degraded", "Missing":
			out = append(out, Finding{
				Rule: RuleArgoDegraded, Severity: SeverityCritical, Object: ref, Workload: ref, Since: at, Evidence: evidence,
				Title: fmt.Sprintf("Argo CD application %s is %s", a.GetName(), health), Detail: strings.TrimSpace("Health: " + health + ". " + oneLine(healthMsg)),
			})
		}
		if reconciled, _, _ := unstructured.NestedString(a.Object, "status", "reconciledAt"); sync == "OutOfSync" && health != "Degraded" && health != "Missing" {
			since := at
			if t, err := time.Parse(time.RFC3339, reconciled); err == nil {
				since = t
			}
			if op, _, _ := unstructured.NestedString(a.Object, "status", "operationState", "phase"); op != "Running" && at.Sub(a.GetCreationTimestamp().Time) > outOfSyncWait {
				out = append(out, Finding{
					Rule: RuleArgoOutOfSync, Severity: SeverityWarning, Object: ref, Workload: ref, Since: since, Evidence: evidence,
					Title: fmt.Sprintf("Argo CD application %s is out of sync", a.GetName()), Detail: "The live state differs from Git and no sync is running.",
				})
			}
		}
	}
	for _, ro := range x.s.Custom["Rollout"] {
		ref := ObjectRef{Kind: "Rollout", Namespace: ro.GetNamespace(), Name: ro.GetName()}
		if phase, _, _ := unstructured.NestedString(ro.Object, "status", "phase"); phase == "Degraded" {
			msg, _, _ := unstructured.NestedString(ro.Object, "status", "message")
			out = append(out, Finding{
				Rule: RuleRolloutDegraded, Severity: SeverityCritical, Object: ref, Workload: ref, Since: at,
				Title: fmt.Sprintf("Argo rollout %s is degraded", ro.GetName()), Detail: oneLine(msg),
			})
		}
	}
	return out
}

// routeWorkload attributes a route problem to the workload behind its first
// backend Service, so it joins that workload's problem.
func (x *index) routeWorkload(r *unstructured.Unstructured, fallback ObjectRef) ObjectRef {
	rules, _, _ := unstructured.NestedSlice(r.Object, "spec", "rules")
	for _, rule := range rules {
		rm, _ := rule.(map[string]any)
		backends, _, _ := unstructured.NestedSlice(rm, "backendRefs")
		for _, b := range backends {
			bm, _ := b.(map[string]any)
			name, ns := str(bm, "name"), str(bm, "namespace")
			if ns == "" {
				ns = r.GetNamespace()
			}
			for i := range x.s.Services {
				if svc := &x.s.Services[i]; svc.Namespace == ns && svc.Name == name && len(svc.Spec.Selector) > 0 {
					if pods := x.podsSelectedBy(ns, svc.Spec.Selector); len(pods) > 0 {
						return x.workloadOf(pods[0])
					}
				}
			}
		}
	}
	return fallback
}

func imagePullDetail(image, msg string) string {
	m := strings.ToLower(msg)
	cause := ""
	switch {
	case strings.Contains(m, "not found") || strings.Contains(m, "manifest unknown"):
		cause = " The tag or repository does not exist."
	case strings.Contains(m, "unauthorized") || strings.Contains(m, "denied") || strings.Contains(m, "authentication required"):
		cause = " The registry refused the credentials (check imagePullSecrets)."
	case strings.Contains(m, "no such host") || strings.Contains(m, "timeout") || strings.Contains(m, "connection refused"):
		cause = " The registry is unreachable from the node."
	case strings.Contains(m, "toomanyrequests") || strings.Contains(m, "rate limit"):
		cause = " The registry is rate-limiting pulls."
	}
	detail := fmt.Sprintf("Pulling %s fails.%s", image, cause)
	if msg != "" {
		detail += " " + truncate(oneLine(msg), 240)
	}
	return detail
}

// exitMeaning explains common container exit codes.
func exitMeaning(code int32) string {
	switch code {
	case 1:
		return " (application error)"
	case 2:
		return " (misuse of a shell builtin or bad arguments)"
	case 126:
		return " (command not executable)"
	case 127:
		return " (command not found)"
	case 137:
		return " (SIGKILL: out of memory or killed by the kubelet)"
	case 139:
		return " (SIGSEGV: segmentation fault)"
	case 143:
		return " (SIGTERM)"
	}
	return ""
}

func reasonSuffix(reason string) string {
	if reason == "" || reason == "Error" || reason == "Completed" {
		return ""
	}
	return ", reason " + reason
}

func podCondition(p *corev1.Pod, t corev1.PodConditionType) *corev1.PodCondition {
	for i := range p.Status.Conditions {
		if p.Status.Conditions[i].Type == t {
			return &p.Status.Conditions[i]
		}
	}
	return nil
}

func deploymentCondition(d *appsv1.Deployment, t appsv1.DeploymentConditionType) *appsv1.DeploymentCondition {
	for i := range d.Status.Conditions {
		if d.Status.Conditions[i].Type == t {
			return &d.Status.Conditions[i]
		}
	}
	return nil
}

func findCondition(obj map[string]any, typ string) map[string]any {
	conds, _, _ := unstructured.NestedSlice(obj, "status", "conditions")
	for _, c := range conds {
		if cm, ok := c.(map[string]any); ok && str(cm, "type") == typ {
			return cm
		}
	}
	return nil
}

func condTime(cm map[string]any) time.Time {
	t, _ := time.Parse(time.RFC3339, str(cm, "lastTransitionTime"))
	return t
}

func str(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

func replicas(p *int32) int32 {
	if p == nil {
		return 1
	}
	return *p
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

func humanDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return strconv.Itoa(int(d.Seconds())) + "s"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m"
	default:
		return strconv.Itoa(int(d.Hours())) + "h"
	}
}
