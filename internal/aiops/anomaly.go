package aiops

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/aiops/signals"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/aiops/stats"
)

// MetricSource runs PromQL range queries (a Prometheus in the target).
type MetricSource interface {
	QueryRange(ctx context.Context, query string, start, end time.Time, step time.Duration) ([]signals.Series, error)
}

// Anomaly and trend rules: symptoms in RED (rate, errors, duration) and USE
// (utilization, saturation) signals, judged against each workload's own
// history.
const (
	RuleMemoryLeak       = "memory-leak"
	RuleAnomalyErrors    = "anomaly-errors"
	RuleAnomalyLatency   = "anomaly-latency"
	RuleAnomalyMemory    = "anomaly-memory"
	RuleAnomalyCPU       = "anomaly-cpu"
	RuleAnomalyThrottled = "anomaly-cpu-throttling"
	RuleAnomalyTraffic   = "anomaly-traffic-drop"
)

// AnomalyConfig tunes anomaly detection; zero values select defaults.
type AnomalyConfig struct {
	// Lookback is the history fetched (default 2h); Step its resolution
	// (default 1m).
	Lookback time.Duration
	Step     time.Duration
	// Recent is how many of the latest steps are judged (default 5); their
	// median must deviate, so a single spike is not an anomaly.
	Recent int
	// MinBaseline is the history needed before judging (default 30 steps).
	MinBaseline int
	// Z is the robust z-score threshold (default 3.5, after Iglewicz and
	// Hoaglin); EWMAZ the threshold against the exponentially weighted
	// baseline (default 3), which keeps slow drifts from counting.
	Z, EWMAZ float64
	// TrendWindow is the history a growth trend is fitted on (default 30m),
	// and TrendHorizon how soon a limit must be reached to report (2h).
	TrendWindow, TrendHorizon time.Duration
}

func (c AnomalyConfig) withDefaults() AnomalyConfig {
	if c.Lookback <= 0 {
		c.Lookback = 2 * time.Hour
	}
	if c.Step <= 0 {
		c.Step = time.Minute
	}
	if c.Recent <= 0 {
		c.Recent = 5
	}
	if c.MinBaseline <= 0 {
		c.MinBaseline = 30
	}
	if c.Z <= 0 {
		c.Z = 3.5
	}
	if c.EWMAZ <= 0 {
		c.EWMAZ = 3
	}
	if c.TrendWindow <= 0 {
		c.TrendWindow = 30 * time.Minute
	}
	if c.TrendHorizon <= 0 {
		c.TrendHorizon = 2 * time.Hour
	}
	return c
}

type (
	aggregation int
	direction   int
	unit        int
)

const (
	aggAvg aggregation = iota // average across pods: per-pod load, unaffected by scaling
	aggMax                    // the worst pod
	aggSum                    // the workload's total
)

const (
	up direction = iota
	down
)

const (
	unitCores unit = iota
	unitBytes
	unitRatio
	unitSeconds
	unitRate
)

// metricSignal is a per-pod PromQL query judged per workload. With denom,
// the value is sum(query)/sum(denom) across the workload's pods.
type metricSignal struct {
	rule, what   string
	query, denom string
	agg          aggregation
	unit         unit
	dir          direction
	// minAbs and minRatio keep statistically significant but irrelevant
	// changes quiet: the median must move by minAbs and by a factor.
	minAbs, minRatio float64
	// minDenom is the denominator needed for a ratio to mean anything.
	minDenom float64
}

const containers = `container!="",container!="POD"`

var metricSignals = []metricSignal{
	{
		rule: RuleAnomalyErrors, what: "HTTP error rate",
		query: `sum by (namespace, pod) (rate(http_requests_total{status=~"5.."}[5m]) or rate(http_requests_total{code=~"5.."}[5m]))`,
		denom: `sum by (namespace, pod) (rate(http_requests_total[5m]))`,
		unit:  unitRatio, dir: up, minAbs: 0.05, minRatio: 2, minDenom: 0.05,
	},
	{
		rule: RuleAnomalyLatency, what: "p95 latency",
		query: `histogram_quantile(0.95, sum by (namespace, pod, le) (rate(http_request_duration_seconds_bucket[5m])))`,
		agg:   aggMax, unit: unitSeconds, dir: up, minAbs: 0.1, minRatio: 2,
	},
	{
		rule: RuleAnomalyTraffic, what: "Request rate",
		query: `sum by (namespace, pod) (rate(http_requests_total[5m]))`,
		agg:   aggSum, unit: unitRate, dir: down, minAbs: 0.2, minRatio: 3,
	},
	{
		rule: RuleAnomalyMemory, what: "Memory use",
		query: `sum by (namespace, pod) (container_memory_working_set_bytes{` + containers + `})`,
		agg:   aggMax, unit: unitBytes, dir: up, minAbs: 64 << 20, minRatio: 1.5,
	},
	{
		rule: RuleAnomalyCPU, what: "CPU usage",
		query: `sum by (namespace, pod) (rate(container_cpu_usage_seconds_total{` + containers + `}[5m]))`,
		agg:   aggAvg, unit: unitCores, dir: up, minAbs: 0.05, minRatio: 2,
	},
	{
		rule: RuleAnomalyThrottled, what: "CPU throttling",
		query: `sum by (namespace, pod) (rate(container_cpu_cfs_throttled_periods_total{` + containers + `}[5m]))`,
		denom: `sum by (namespace, pod) (rate(container_cpu_cfs_periods_total{` + containers + `}[5m]))`,
		unit:  unitRatio, dir: up, minAbs: 0.15, minRatio: 2, minDenom: 0.1,
	},
}

// infraNamespaces hold cluster plumbing whose resource use is not the
// user's concern.
var infraNamespaces = map[string]bool{"kube-system": true, "kube-public": true, "kube-node-lease": true, "local-path-storage": true}

// DetectAnomalies judges each workload's RED and USE signals against its
// own history: a robust baseline (median and MAD) and an exponentially
// weighted one must both find the recent median far off, by an absolute
// and a relative margin. It also projects memory growth to the pods'
// limits. Signals a target does not export are skipped; errors for some
// signals are returned alongside the findings of the others.
func DetectAnomalies(ctx context.Context, src MetricSource, s *Snapshot, now time.Time, cfg AnomalyConfig) ([]Finding, error) {
	cfg = cfg.withDefaults()
	end := now.Truncate(cfg.Step)
	start := end.Add(-cfg.Lookback)
	n := int(cfg.Lookback/cfg.Step) + 1
	r := newPodResolver(newIndex(s))
	var (
		out  []Finding
		errs []error
	)
	for i := range metricSignals {
		sig := &metricSignals[i]
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		num, err := src.QueryRange(ctx, sig.query, start, end, cfg.Step)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", sig.rule, err))
			continue
		}
		var den []signals.Series
		if sig.denom != "" && len(num) > 0 {
			if den, err = src.QueryRange(ctx, sig.denom, start, end, cfg.Step); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", sig.rule, err))
				continue
			}
		}
		for _, w := range aggregate(sig, num, den, r, start, cfg.Step, n) {
			if f, ok := judge(sig, w, start, cfg); ok {
				out = append(out, f)
			}
			if sig.rule == RuleAnomalyMemory {
				if f, ok := memoryTrend(sig, w, r, start, cfg); ok {
					out = append(out, f)
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b Finding) int { return strings.Compare(a.Key(), b.Key()) })
	return out, errors.Join(errs...)
}

// workloadSeries is a signal's values for one workload, one per step (NaN
// where there is no data).
type workloadSeries struct {
	ref    ObjectRef
	values []float64
}

type accum struct {
	sum, max, den []float64
	count         []int
}

// aggregate folds per-pod series into per-workload series aligned on the
// step grid.
func aggregate(sig *metricSignal, num, den []signals.Series, r *podResolver, start time.Time, step time.Duration, n int) []workloadSeries {
	acc := map[ObjectRef]*accum{}
	var order []ObjectRef
	get := func(ref ObjectRef) *accum {
		a, ok := acc[ref]
		if !ok {
			a = &accum{sum: make([]float64, n), max: nans(n), den: make([]float64, n), count: make([]int, n)}
			acc[ref] = a
			order = append(order, ref)
		}
		return a
	}
	fold := func(series []signals.Series, isDen bool) {
		for _, s := range series {
			ref, ok := r.workload(s.Labels["namespace"], s.Labels["pod"])
			if !ok {
				continue
			}
			a := get(ref)
			for _, p := range s.Points {
				i := int(math.Round(float64(p.T.Sub(start)) / float64(step)))
				if i < 0 || i >= n {
					continue
				}
				if isDen {
					a.den[i] += p.V
					continue
				}
				a.sum[i] += p.V
				a.count[i]++
				a.max[i] = math.Max(nanTo(a.max[i], math.Inf(-1)), p.V)
			}
		}
	}
	fold(num, false)
	fold(den, true)
	out := make([]workloadSeries, 0, len(order))
	for _, ref := range order {
		a := acc[ref]
		vals := nans(n)
		for i := range n {
			switch {
			case sig.denom != "":
				if a.den[i] >= sig.minDenom {
					vals[i] = a.sum[i] / a.den[i]
				}
			case a.count[i] == 0:
			case sig.agg == aggAvg:
				vals[i] = a.sum[i] / float64(a.count[i])
			case sig.agg == aggMax:
				vals[i] = a.max[i]
			default:
				vals[i] = a.sum[i]
			}
		}
		out = append(out, workloadSeries{ref: ref, values: vals})
	}
	return out
}

// judge decides whether the recent values of a series are anomalous.
func judge(sig *metricSignal, w workloadSeries, start time.Time, cfg AnomalyConfig) (Finding, bool) {
	n := len(w.values)
	if n <= cfg.Recent {
		return Finding{}, false
	}
	recent := stats.Finite(w.values[n-cfg.Recent:])
	base := w.values[:n-cfg.Recent]
	b := stats.NewBaseline(base)
	if len(recent) < (cfg.Recent+1)/2 || b.N < cfg.MinBaseline {
		return Finding{}, false
	}
	cur := stats.Median(recent)
	floor := sig.minAbs / 3
	z := b.Z(cur, floor)
	e := stats.EWMA{Alpha: 0.1}
	for _, v := range base {
		e.Update(v)
	}
	ez := e.Z(cur, floor)
	delta := cur - b.Median
	var ok bool
	switch sig.dir {
	case up:
		ok = z >= cfg.Z && ez >= cfg.EWMAZ && delta >= sig.minAbs && (b.Median <= 0 || cur >= b.Median*sig.minRatio)
	case down:
		ok = z <= -cfg.Z && ez <= -cfg.EWMAZ && -delta >= sig.minAbs && cur*sig.minRatio <= b.Median
	}
	if !ok {
		return Finding{}, false
	}
	// The anomaly started where the values last crossed into the abnormal
	// range.
	first := n - 1
	for i := n - 1; i >= 0; i-- {
		v := w.values[i]
		if math.IsNaN(v) {
			continue
		}
		if (sig.dir == up && v-b.Median < sig.minAbs) || (sig.dir == down && b.Median-v < sig.minAbs) {
			break
		}
		first = i
	}
	since := start.Add(time.Duration(first) * cfg.Step)
	verb := "is"
	if sig.dir == down {
		verb = "dropped to"
	}
	sev := SeverityWarning
	if sig.rule == RuleAnomalyErrors && cur >= 0.5 {
		sev = SeverityCritical
	}
	query := sig.query
	if sig.denom != "" {
		query = "(" + sig.query + ") / (" + sig.denom + ")"
	}
	return Finding{
		Rule: sig.rule, Severity: sev, Object: w.ref, Workload: w.ref, Since: since,
		Title: fmt.Sprintf("%s of %s %s %s, usually %s", sig.what, w.ref, verb, format(sig.unit, cur), format(sig.unit, b.Median)),
		Detail: fmt.Sprintf("The median of the last %s is %s against a median of %s over the previous %s (robust z %.1f, EWMA z %.1f).",
			humanDuration(time.Duration(cfg.Recent)*cfg.Step), format(sig.unit, cur), format(sig.unit, b.Median),
			humanDuration(time.Duration(n-cfg.Recent)*cfg.Step), z, ez),
		Evidence: []string{
			fmt.Sprintf("baseline: median %s, robust σ %s, %d samples", format(sig.unit, b.Median), format(sig.unit, b.Sigma(0)), b.N),
			"recent: " + sparkline(w.values[max(0, n-30):], sig.unit),
			"PromQL: " + query,
		},
	}, true
}

// memoryTrend projects steady memory growth to the pods' memory limit: a
// leak found before the OOM kill.
func memoryTrend(sig *metricSignal, w workloadSeries, r *podResolver, start time.Time, cfg AnomalyConfig) (Finding, bool) {
	limit := r.memoryLimit(w.ref)
	k := int(cfg.TrendWindow / cfg.Step)
	n := len(w.values)
	if limit <= 0 || n < k || k < 10 {
		return Finding{}, false
	}
	ys := w.values[n-k:]
	xs := make([]float64, k)
	for i := range xs {
		xs[i] = float64(i)
	}
	fit, ok := stats.LinearFit(xs, ys)
	finite := stats.Finite(ys)
	if !ok || fit.N < k*2/3 || fit.Slope <= 0 || fit.R2 < 0.8 || len(finite) == 0 {
		return Finding{}, false
	}
	cur := finite[len(finite)-1]
	perStep := fit.Slope
	steps := (limit - cur) / perStep
	eta := time.Duration(math.Max(steps, 0) * float64(cfg.Step))
	if eta > cfg.TrendHorizon {
		return Finding{}, false
	}
	sev := SeverityWarning
	if eta <= 15*time.Minute {
		sev = SeverityCritical
	}
	perMin := perStep * float64(time.Minute) / float64(cfg.Step)
	return Finding{
		Rule: RuleMemoryLeak, Severity: sev, Object: w.ref, Workload: w.ref, Since: start.Add(time.Duration(n-k) * cfg.Step),
		Title: fmt.Sprintf("Memory of %s grows %s/min and reaches its %s limit in about %s", w.ref, format(unitBytes, perMin), format(unitBytes, limit), humanDuration(eta)),
		Detail: fmt.Sprintf("Working set is %s of a %s limit and has grown steadily for %s (R² %.2f); the kernel OOM-kills the container at the limit.",
			format(unitBytes, cur), format(unitBytes, limit), humanDuration(cfg.TrendWindow), fit.R2),
		Evidence: []string{
			fmt.Sprintf("linear fit over %s: +%s/min, R² %.2f", humanDuration(cfg.TrendWindow), format(unitBytes, perMin), fit.R2),
			"recent: " + sparkline(ys, unitBytes),
			"PromQL: " + sig.query,
		},
	}, true
}

// podResolver maps pods, including ones gone since, to workloads.
type podResolver struct {
	x    *index
	pods map[string]*corev1.Pod
	// names of the workloads per namespace and kind, for pods that no
	// longer exist
	deployments, statefulsets, daemonsets map[string][]string
}

func newPodResolver(x *index) *podResolver {
	r := &podResolver{x: x, pods: map[string]*corev1.Pod{}, deployments: map[string][]string{}, statefulsets: map[string][]string{}, daemonsets: map[string][]string{}}
	s := x.s
	for i := range s.Pods {
		r.pods[key(s.Pods[i].Namespace, s.Pods[i].Name)] = &s.Pods[i]
	}
	for i := range s.Deployments {
		d := &s.Deployments[i]
		r.deployments[d.Namespace] = append(r.deployments[d.Namespace], d.Name)
	}
	for i := range s.StatefulSets {
		d := &s.StatefulSets[i]
		r.statefulsets[d.Namespace] = append(r.statefulsets[d.Namespace], d.Name)
	}
	for i := range s.DaemonSets {
		d := &s.DaemonSets[i]
		r.daemonsets[d.Namespace] = append(r.daemonsets[d.Namespace], d.Name)
	}
	return r
}

// workload resolves a pod by its owner, or for a pod that is gone (an old
// rollout's) by the naming conventions of its controller.
func (r *podResolver) workload(ns, pod string) (ObjectRef, bool) {
	if ns == "" || pod == "" || infraNamespaces[ns] {
		return ObjectRef{}, false
	}
	if p, ok := r.pods[key(ns, pod)]; ok {
		return r.x.workloadOf(p), true
	}
	best := ObjectRef{}
	try := func(kind string, names []string, suffixOK func(string) bool) {
		for _, name := range names {
			if rest, ok := strings.CutPrefix(pod, name+"-"); ok && suffixOK(rest) && len(name) > len(best.Name) {
				best = ObjectRef{Kind: kind, Namespace: ns, Name: name}
			}
		}
	}
	try("Deployment", r.deployments[ns], replicaSetPodSuffix)
	try("StatefulSet", r.statefulsets[ns], ordinalSuffix)
	try("DaemonSet", r.daemonsets[ns], randomSuffix)
	return best, best.Name != ""
}

// memoryLimit is the smallest per-pod memory limit among the workload's
// pods, 0 if any container is unlimited.
func (r *podResolver) memoryLimit(ref ObjectRef) float64 {
	best := 0.0
	for _, p := range r.pods {
		if p.Namespace != ref.Namespace || r.x.workloadOf(p) != ref || p.Status.Phase != corev1.PodRunning {
			continue
		}
		total := 0.0
		for i := range p.Spec.Containers {
			q, ok := p.Spec.Containers[i].Resources.Limits[corev1.ResourceMemory]
			if !ok || q.IsZero() {
				total = 0
				break
			}
			total += q.AsApproximateFloat64()
		}
		if total > 0 && (best == 0 || total < best) {
			best = total
		}
	}
	return best
}

// replicaSetPodSuffix matches "<template-hash>-<random>", as in web-666ff49568-w5zhl.
func replicaSetPodSuffix(s string) bool {
	h, rnd, ok := strings.Cut(s, "-")
	return ok && len(h) >= 5 && len(h) <= 10 && alnum(h) && randomSuffix(rnd)
}

func ordinalSuffix(s string) bool {
	_, err := strconv.Atoi(s)
	return err == nil && s != "" && s[0] != '-' && s[0] != '+'
}

func randomSuffix(s string) bool { return len(s) == 5 && alnum(s) }

func alnum(s string) bool {
	for i := range len(s) {
		if c := s[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return s != ""
}

func nans(n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = math.NaN()
	}
	return out
}

func nanTo(v, def float64) float64 {
	if math.IsNaN(v) {
		return def
	}
	return v
}

// format renders a value in its unit.
func format(u unit, v float64) string {
	switch u {
	case unitCores:
		if math.Abs(v) < 1 {
			return strconv.FormatFloat(v*1000, 'f', 0, 64) + "m CPU"
		}
		return strconv.FormatFloat(v, 'f', 2, 64) + " CPU"
	case unitBytes:
		const mi, gi = 1 << 20, 1 << 30
		if math.Abs(v) >= gi {
			return strconv.FormatFloat(v/gi, 'f', 1, 64) + " GiB"
		}
		return strconv.FormatFloat(v/mi, 'f', 0, 64) + " MiB"
	case unitRatio:
		return strconv.FormatFloat(v*100, 'f', 1, 64) + "%"
	case unitSeconds:
		if math.Abs(v) < 1 {
			return strconv.FormatFloat(v*1000, 'f', 0, 64) + "ms"
		}
		return strconv.FormatFloat(v, 'f', 2, 64) + "s"
	default:
		return strconv.FormatFloat(v, 'g', 3, 64) + "/s"
	}
}

// sparkline draws values as block characters, with the range, so a reader
// sees the shape of a change in a single line of evidence.
func sparkline(vals []float64, u unit) string {
	finite := stats.Finite(vals)
	if len(finite) == 0 {
		return "(no data)"
	}
	lo, hi := slices.Min(finite), slices.Max(finite)
	const bars = "▁▂▃▄▅▆▇█"
	runes := []rune(bars)
	var b strings.Builder
	for _, v := range vals {
		if math.IsNaN(v) {
			b.WriteRune(' ')
			continue
		}
		i := 0
		if hi > lo {
			i = int((v - lo) / (hi - lo) * float64(len(runes)-1))
		}
		b.WriteRune(runes[i])
	}
	return fmt.Sprintf("%s (%s – %s)", b.String(), format(u, lo), format(u, hi))
}
