package aiops

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/aiops/logmine"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/aiops/signals"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/redact"
)

// LogSource reads container logs.
type LogSource interface {
	PodLogs(ctx context.Context, namespace, pod string, o signals.PodLogOptions) ([]signals.LogLine, error)
}

// RuleNewLogErrors flags error log patterns that arrived with a rollout.
const RuleNewLogErrors = "new-log-errors"

// LogOptions bound log mining; zero values select defaults.
type LogOptions struct {
	// Since is how far back logs are read (default 1h).
	Since time.Duration
	// PodsPerRevision caps the pods read per revision (default 3); pods
	// that restart or are not ready are read first.
	PodsPerRevision int
	// BytesPerContainer caps each log read (default 256 KiB).
	BytesPerContainer int64
}

func (o LogOptions) withDefaults() LogOptions {
	if o.Since <= 0 {
		o.Since = time.Hour
	}
	if o.PodsPerRevision <= 0 {
		o.PodsPerRevision = 3
	}
	if o.BytesPerContainer <= 0 {
		o.BytesPerContainer = 256 << 10
	}
	return o
}

// LogPattern is a log template and where it occurred.
type LogPattern struct {
	Template string         `json:"template"`
	Count    int            `json:"count"`
	Sample   string         `json:"sample"`
	First    time.Time      `json:"first,omitzero"`
	Last     time.Time      `json:"last,omitzero"`
	ByRev    map[string]int `json:"byRevision,omitempty"`
	// New marks a template seen only in the newest revision while older
	// revisions' logs were read too.
	New   bool `json:"new,omitempty"`
	Error bool `json:"error,omitempty"`
}

// LogReport is a workload's logs reduced to templates.
type LogReport struct {
	Workload ObjectRef `json:"workload"`
	// Revisions are oldest first; "" for workloads without revisions.
	Revisions []string     `json:"revisions"`
	Pods      []string     `json:"pods"`
	Lines     int          `json:"lines"`
	Patterns  []LogPattern `json:"patterns"`
	Warnings  []string     `json:"warnings,omitempty"`
}

// Newest is the newest revision read.
func (r *LogReport) Newest() string {
	if len(r.Revisions) == 0 {
		return ""
	}
	return r.Revisions[len(r.Revisions)-1]
}

// MineLogs reads the recent logs of a workload's pods (and of crashed
// container instances) and mines them into templates, tagged by rollout
// revision so patterns new in the latest revision stand out. ref may name
// a Pod. Secrets are redacted from samples.
func MineLogs(ctx context.Context, src LogSource, s *Snapshot, ref ObjectRef, o LogOptions) (*LogReport, error) {
	o = o.withDefaults()
	x := newIndex(s)
	groups := revisionGroups(x, ref)
	rep := &LogReport{Workload: ref}
	if len(groups) == 0 {
		return rep, nil
	}
	m := logmine.New(logmine.Config{})
	for _, g := range groups {
		rep.Revisions = append(rep.Revisions, g.revision)
		for _, p := range g.pods[:min(len(g.pods), o.PodsPerRevision)] {
			rep.Pods = append(rep.Pods, p.Name)
			for ci := range min(len(p.Spec.Containers), 3) {
				name := p.Spec.Containers[ci].Name
				reads := []signals.PodLogOptions{{Container: name, Since: o.Since, LimitBytes: o.BytesPerContainer}}
				if restarts(p, name) > 0 {
					reads = append(reads, signals.PodLogOptions{Container: name, Previous: true, LimitBytes: o.BytesPerContainer})
				}
				for _, ro := range reads {
					lines, err := src.PodLogs(ctx, p.Namespace, p.Name, ro)
					if err != nil {
						if ctx.Err() != nil {
							return nil, ctx.Err()
						}
						rep.Warnings = append(rep.Warnings, fmt.Sprintf("%s/%s: %v", p.Name, name, err))
						continue
					}
					for _, l := range lines {
						m.Add(l.Line, l.T, g.revision)
					}
				}
			}
		}
	}
	rep.Lines = m.Lines()
	newest := rep.Newest()
	older := len(groups) > 1
	r := redact.Redactor{}
	for _, c := range m.Clusters() {
		p := LogPattern{
			Template: r.Redact(c.Template()), Count: c.Count, Sample: r.Redact(c.Sample), First: c.First, Last: c.Last,
			ByRev: c.Tags, Error: errorLike(c.Template()),
		}
		p.New = older && c.Tags[newest] == c.Count
		rep.Patterns = append(rep.Patterns, p)
	}
	slices.SortStableFunc(rep.Patterns, func(a, b LogPattern) int {
		if d := patternRank(b) - patternRank(a); d != 0 {
			return d
		}
		return b.Count - a.Count
	})
	return rep, nil
}

func patternRank(p LogPattern) int {
	switch {
	case p.New && p.Error:
		return 2
	case p.Error:
		return 1
	}
	return 0
}

type revisionGroup struct {
	revision string
	order    int64
	pods     []*corev1.Pod
}

// revisionGroups returns a workload's pods grouped by rollout revision,
// oldest revision first, the most informative pods (restarting, not
// ready, newest) first within each.
func revisionGroups(x *index, ref ObjectRef) []*revisionGroup {
	byRev := map[string]*revisionGroup{}
	for i := range x.s.Pods {
		p := &x.s.Pods[i]
		if p.Namespace != ref.Namespace {
			continue
		}
		if ref.Kind == "Pod" {
			if p.Name != ref.Name {
				continue
			}
		} else if x.workloadOf(p) != ref {
			continue
		}
		rev, order := x.revisionOf(p, ref)
		g, ok := byRev[rev]
		if !ok {
			g = &revisionGroup{revision: rev, order: order}
			byRev[rev] = g
		}
		g.order = max(g.order, order)
		g.pods = append(g.pods, p)
	}
	out := make([]*revisionGroup, 0, len(byRev))
	for _, g := range byRev {
		slices.SortStableFunc(g.pods, func(a, b *corev1.Pod) int {
			if d := podInterest(b) - podInterest(a); d != 0 {
				return d
			}
			return b.CreationTimestamp.Compare(a.CreationTimestamp.Time)
		})
		out = append(out, g)
	}
	slices.SortFunc(out, func(a, b *revisionGroup) int {
		if a.order != b.order {
			if a.order < b.order {
				return -1
			}
			return 1
		}
		return strings.Compare(a.revision, b.revision)
	})
	return out
}

// revisionOf names a pod's rollout revision ("rev 7" for Deployments, the
// controller revision hash otherwise) and orders revisions: the
// Deployment revision number, else the newest pod's creation time.
func (x *index) revisionOf(p *corev1.Pod, ref ObjectRef) (string, int64) {
	created := p.CreationTimestamp.Unix()
	if h := p.Labels["pod-template-hash"]; h != "" && ref.Kind == "Deployment" {
		for i := range x.s.ReplicaSets {
			rs := &x.s.ReplicaSets[i]
			if rs.Namespace == p.Namespace && (rs.Labels["pod-template-hash"] == h || rs.Name == ref.Name+"-"+h) {
				if n, err := strconv.ParseInt(rs.Annotations["deployment.kubernetes.io/revision"], 10, 64); err == nil {
					return "rev " + strconv.FormatInt(n, 10), n
				}
			}
		}
		return h, created
	}
	if h := p.Labels["controller-revision-hash"]; h != "" {
		return h, created
	}
	return "", created
}

func podInterest(p *corev1.Pod) int {
	score := 0
	for i := range p.Status.ContainerStatuses {
		cs := &p.Status.ContainerStatuses[i]
		if cs.RestartCount > 0 {
			score += 2
		}
		if !cs.Ready {
			score++
		}
	}
	return score
}

func restarts(p *corev1.Pod, container string) int32 {
	for i := range p.Status.ContainerStatuses {
		if cs := &p.Status.ContainerStatuses[i]; cs.Name == container {
			return cs.RestartCount
		}
	}
	return 0
}

var errorWords = []string{
	"error", "err=", "fail", "fatal", "panic", "exception", "refused", "timeout", "timed out", "denied", "unable to",
	"cannot", "could not", "crash", "traceback", "segfault", "out of memory", "unreachable", "no such host", "invalid",
}

// errorLike reports whether a template reads like a failure.
func errorLike(tmpl string) bool {
	if strings.HasPrefix(tmpl, "E ") || strings.HasPrefix(tmpl, "F ") {
		return true // klog error and fatal severities
	}
	lower := strings.ToLower(tmpl)
	for _, w := range errorWords {
		if strings.Contains(lower, w) {
			return true
		}
	}
	return false
}

// maxLogWorkloads bounds the log reads of one scan.
const maxLogWorkloads = 5

// DetectLogChanges finds error log patterns that appeared with a
// workload's newest revision while pods of an older revision still run:
// the signature of a bad rollout, caught while it is still rolling out.
func DetectLogChanges(ctx context.Context, src LogSource, s *Snapshot) ([]Finding, error) {
	x := newIndex(s)
	var out []Finding
	checked := 0
	for i := range s.Deployments {
		d := &s.Deployments[i]
		if infraNamespaces[d.Namespace] {
			continue
		}
		ref := ObjectRef{Kind: "Deployment", Namespace: d.Namespace, Name: d.Name}
		groups := revisionGroups(x, ref)
		if len(groups) < 2 {
			continue
		}
		if checked == maxLogWorkloads {
			break
		}
		checked++
		rep, err := MineLogs(ctx, src, s, ref, LogOptions{Since: 30 * time.Minute, PodsPerRevision: 2})
		if err != nil {
			return out, err
		}
		if f, ok := newErrorFinding(rep); ok {
			out = append(out, f)
		}
	}
	return out, nil
}

func newErrorFinding(rep *LogReport) (Finding, bool) {
	var fresh []LogPattern
	for _, p := range rep.Patterns {
		if p.New && p.Error && p.Count >= 2 {
			fresh = append(fresh, p)
		}
	}
	if len(fresh) == 0 {
		return Finding{}, false
	}
	top := fresh[0]
	title := fmt.Sprintf("New error log pattern in %s since %s: %q (×%d)", rep.Workload, rep.Newest(), truncate(top.Template, 90), top.Count)
	if len(fresh) > 1 {
		title += fmt.Sprintf(" (+%d more)", len(fresh)-1)
	}
	f := Finding{
		Rule: RuleNewLogErrors, Severity: SeverityWarning, Object: rep.Workload, Workload: rep.Workload, Since: top.First, Title: title,
		Detail: fmt.Sprintf("Pods of %s log errors that pods of the previous revision do not: the new version is likely broken. "+
			"Templates were mined from %d log lines of %d pods.", rep.Newest(), rep.Lines, len(rep.Pods)),
	}
	for _, p := range fresh[:min(len(fresh), 3)] {
		f.Evidence = append(f.Evidence, fmt.Sprintf("×%d %s — e.g. %s", p.Count, p.Template, truncate(p.Sample, 160)))
	}
	return f, true
}
