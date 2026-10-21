// Package signals reads a target's telemetry: Prometheus metrics and Loki
// logs through the Kubernetes API server's service proxy, which needs only
// GET and so works on read-only attached clusters, and container logs
// through the pods API.
package signals

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/kube"
)

// Backend is a kind of telemetry service.
type Backend string

// Backends hangar can query.
const (
	Prometheus Backend = "Prometheus"
	Loki       Backend = "Loki"
)

// Endpoint is a Service port serving a backend.
type Endpoint struct {
	Namespace string
	Name      string
	Port      int32
}

func (e Endpoint) String() string { return e.Namespace + "/" + e.Name }

// Find returns the first Service in services that serves the backend: the
// kube-prometheus-stack, Prometheus community chart and Loki chart naming
// conventions (operator and headless helper services excluded).
func Find(services []corev1.Service, b Backend) (Endpoint, bool) {
	for i := range services {
		svc := &services[i]
		for _, p := range svc.Spec.Ports {
			if matches(b, svc.Name, p.Port) {
				return Endpoint{Namespace: svc.Namespace, Name: svc.Name, Port: p.Port}, true
			}
		}
	}
	return Endpoint{}, false
}

func matches(b Backend, name string, port int32) bool {
	switch b {
	case Prometheus:
		return port == 9090 && strings.Contains(name, "prometheus") && !strings.Contains(name, "operator") && !strings.Contains(name, "operated")
	case Loki:
		return strings.Contains(name, "loki") && !strings.Contains(name, "headless") && !strings.Contains(name, "memberlist") &&
			(port == 3100 || (strings.Contains(name, "gateway") && port == 80))
	}
	return false
}

// NotFound is the error for a target without the backend, with a hint.
func NotFound(b Backend) error {
	return errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "no %s found in this target", b),
		"labs get "+string(b)+" with the observability profile")
}

// Client queries one endpoint through the service proxy.
type Client struct {
	Kube     kubernetes.Interface
	Endpoint Endpoint
}

// maxBody bounds a proxied response.
const maxBody = 64 << 20

// Get proxies a GET request to path on the endpoint. Responses over 64 MiB
// are refused rather than buffered.
func (c *Client) Get(ctx context.Context, path string, params map[string]string) ([]byte, error) {
	e := c.Endpoint
	rc, err := c.Kube.CoreV1().Services(e.Namespace).ProxyGet("http", e.Name, strconv.Itoa(int(e.Port)), path, params).Stream(ctx)
	if err != nil {
		return nil, kube.Classify(err)
	}
	defer func() { _ = rc.Close() }()
	body, err := io.ReadAll(io.LimitReader(rc, maxBody+1))
	if err != nil {
		return nil, kube.Classify(err)
	}
	if len(body) > maxBody {
		return nil, errdefs.Newf(errdefs.KindInvalidArgument, "%s answered %s with more than %d MiB; narrow the query", e.String(), path, maxBody>>20)
	}
	return body, nil
}

// Point is one sample.
type Point struct {
	T time.Time
	V float64
}

// Series is a labeled time series; instant queries yield one point.
type Series struct {
	Labels map[string]string
	Points []Point
}

// Name renders the series like PromQL: name{label="value",...}.
func (s Series) Name() string {
	keys := make([]string, 0, len(s.Labels))
	for k := range s.Labels {
		if k != "__name__" {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	var b strings.Builder
	b.WriteString(s.Labels["__name__"])
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(k + "=" + strconv.Quote(s.Labels[k]))
	}
	b.WriteByte('}')
	return b.String()
}

// Result is a decoded Prometheus query result.
type Result struct {
	Type   string // vector, matrix or scalar
	Series []Series
}

// Query runs an instant PromQL query.
func (c *Client) Query(ctx context.Context, q string, at time.Time) (*Result, error) {
	params := map[string]string{"query": q}
	if !at.IsZero() {
		params["time"] = strconv.FormatInt(at.Unix(), 10)
	}
	return c.prom(ctx, "api/v1/query", params)
}

// QueryRange runs a PromQL range query.
func (c *Client) QueryRange(ctx context.Context, q string, start, end time.Time, step time.Duration) ([]Series, error) {
	r, err := c.prom(ctx, "api/v1/query_range", map[string]string{
		"query": q, "start": strconv.FormatInt(start.Unix(), 10), "end": strconv.FormatInt(end.Unix(), 10),
		"step": strconv.FormatFloat(step.Seconds(), 'f', -1, 64),
	})
	if err != nil {
		return nil, err
	}
	return r.Series, nil
}

func (c *Client) prom(ctx context.Context, path string, params map[string]string) (*Result, error) {
	body, err := c.Get(ctx, path, params)
	if err != nil {
		return nil, err
	}
	return DecodeProm(body)
}

// DecodeProm decodes a Prometheus HTTP API response.
func DecodeProm(body []byte) (*Result, error) {
	var r struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			ResultType string          `json:"resultType"`
			Result     json.RawMessage `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("decoding the Prometheus response: %w", err)
	}
	if r.Status != "success" {
		return nil, errdefs.Newf(errdefs.KindInvalidArgument, "Prometheus: %s", r.Error)
	}
	out := &Result{Type: r.Data.ResultType}
	switch r.Data.ResultType {
	case "vector", "matrix":
		var items []struct {
			Metric map[string]string `json:"metric"`
			Value  []any             `json:"value"`
			Values [][]any           `json:"values"`
		}
		if err := json.Unmarshal(r.Data.Result, &items); err != nil {
			return nil, fmt.Errorf("decoding the Prometheus result: %w", err)
		}
		out.Series = make([]Series, 0, len(items))
		for _, it := range items {
			s := Series{Labels: it.Metric}
			if p, ok := point(it.Value); ok {
				s.Points = append(s.Points, p)
			}
			s.Points = slices.Grow(s.Points, len(it.Values))
			for _, v := range it.Values {
				if p, ok := point(v); ok {
					s.Points = append(s.Points, p)
				}
			}
			out.Series = append(out.Series, s)
		}
	case "scalar":
		var v []any
		if err := json.Unmarshal(r.Data.Result, &v); err != nil {
			return nil, fmt.Errorf("decoding the Prometheus result: %w", err)
		}
		if p, ok := point(v); ok {
			out.Series = []Series{{Labels: map[string]string{}, Points: []Point{p}}}
		}
	}
	return out, nil
}

// point decodes [unix seconds, "value"]; NaN and infinite samples are kept
// out because they carry no signal.
func point(v []any) (Point, bool) {
	if len(v) != 2 {
		return Point{}, false
	}
	ts, ok := v[0].(float64)
	s, ok2 := v[1].(string)
	if !ok || !ok2 {
		return Point{}, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return Point{}, false
	}
	sec, frac := math.Modf(ts)
	return Point{T: time.Unix(int64(sec), int64(frac*1e9)).UTC(), V: f}, true
}

// LogLine is one log line with its time and source labels.
type LogLine struct {
	T      time.Time
	Labels map[string]string
	Line   string
}

// LokiRange runs a LogQL log query, newest lines first up to limit, and
// returns the lines oldest first.
func (c *Client) LokiRange(ctx context.Context, q string, start, end time.Time, limit int) ([]LogLine, error) {
	body, err := c.Get(ctx, "loki/api/v1/query_range", map[string]string{
		"query": q, "limit": strconv.Itoa(limit), "direction": "backward",
		"start": strconv.FormatInt(start.UnixNano(), 10), "end": strconv.FormatInt(end.UnixNano(), 10),
	})
	if err != nil {
		return nil, err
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
		return nil, fmt.Errorf("decoding the Loki response: %w", err)
	}
	var out []LogLine
	for _, s := range r.Data.Result {
		for _, v := range s.Values {
			ns, err := strconv.ParseInt(v[0], 10, 64)
			if err != nil {
				continue
			}
			out = append(out, LogLine{T: time.Unix(0, ns).UTC(), Labels: s.Stream, Line: v[1]})
		}
	}
	slices.SortStableFunc(out, func(a, b LogLine) int { return a.T.Compare(b.T) })
	return out, nil
}

// KubeLogs reads container logs through the pods API.
type KubeLogs struct{ Kube kubernetes.Interface }

// PodLogs implements aiops.LogSource.
func (k KubeLogs) PodLogs(ctx context.Context, namespace, pod string, o PodLogOptions) ([]LogLine, error) {
	return PodLogs(ctx, k.Kube, namespace, pod, o)
}

// PodLogOptions select container logs.
type PodLogOptions struct {
	Container string
	Previous  bool
	Since     time.Duration
	// LimitBytes bounds the read (default 1 MiB).
	LimitBytes int64
}

// PodLogs reads a container's log with timestamps.
func PodLogs(ctx context.Context, k kubernetes.Interface, namespace, pod string, o PodLogOptions) ([]LogLine, error) {
	limit := o.LimitBytes
	if limit <= 0 {
		limit = 1 << 20
	}
	opts := &corev1.PodLogOptions{Container: o.Container, Previous: o.Previous, Timestamps: true, LimitBytes: &limit}
	if o.Since > 0 {
		secs := int64(o.Since.Seconds())
		opts.SinceSeconds = &secs
	}
	raw, err := k.CoreV1().Pods(namespace).GetLogs(pod, opts).DoRaw(ctx)
	if err != nil {
		return nil, kube.Classify(err)
	}
	return ParseTimestamped(raw, map[string]string{"namespace": namespace, "pod": pod, "container": o.Container}), nil
}

// ParseTimestamped splits kubelet log output, whose lines start with an
// RFC 3339 timestamp, into lines. Lines without one keep a zero time.
func ParseTimestamped(raw []byte, labels map[string]string) []LogLine {
	var out []LogLine
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		var t time.Time
		if ts, rest, ok := strings.Cut(line, " "); ok {
			if parsed, err := time.Parse(time.RFC3339Nano, ts); err == nil {
				t, line = parsed.UTC(), rest
			}
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		out = append(out, LogLine{T: t, Labels: labels, Line: line})
	}
	return out
}
