package signals

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	restclient "k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
)

func svc(ns, name string, port int32) corev1.Service {
	return corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: port}}}}
}

func TestFind(t *testing.T) {
	t.Parallel()
	services := []corev1.Service{
		svc("monitoring", "kube-prometheus-stack-operator", 443),
		svc("monitoring", "prometheus-operated", 9090),
		svc("monitoring", "kube-prometheus-stack-prometheus", 9090),
		svc("logging", "loki-headless", 3100),
		svc("logging", "loki-gateway", 80),
	}
	if ep, ok := Find(services, Prometheus); !ok || ep.String() != "monitoring/kube-prometheus-stack-prometheus" || ep.Port != 9090 {
		t.Fatalf("prometheus = %+v, %v", ep, ok)
	}
	if ep, ok := Find(services, Loki); !ok || ep.String() != "logging/loki-gateway" {
		t.Fatalf("loki = %+v, %v", ep, ok)
	}
	if _, ok := Find(services[:2], Prometheus); ok {
		t.Fatal("operator services are not Prometheus")
	}
	if err := NotFound(Loki); !errdefs.IsNotFound(err) || len(errdefs.Hints(err)) != 1 {
		t.Fatalf("not found = %v", err)
	}
}

type proxyResponse struct{ body string }

func (p proxyResponse) DoRaw(context.Context) ([]byte, error) { return []byte(p.body), nil }
func (p proxyResponse) Stream(context.Context) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(p.body)), nil
}

var _ restclient.ResponseWrapper = proxyResponse{}

func client(t *testing.T, body string, got *k8stesting.ProxyGetAction) *Client {
	t.Helper()
	cs := kubefake.NewClientset()
	cs.PrependProxyReactor("services", func(a k8stesting.Action) (bool, restclient.ResponseWrapper, error) {
		*got = a.(k8stesting.ProxyGetAction)
		return true, proxyResponse{body}, nil
	})
	return &Client{Kube: cs, Endpoint: Endpoint{Namespace: "monitoring", Name: "prom", Port: 9090}}
}

func TestPrometheus(t *testing.T) {
	t.Parallel()
	var got k8stesting.ProxyGetAction
	c := client(t, `{"status":"success","data":{"resultType":"matrix","result":[
		{"metric":{"__name__":"up","pod":"web-1","namespace":"shop"},"values":[[1714557600,"1"],[1714557660.5,"NaN"],[1714557720,"0"]]}]}}`, &got)
	start := time.Unix(1714557600, 0)
	series, err := c.QueryRange(t.Context(), "up", start, start.Add(2*time.Minute), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if got.GetPath() != "api/v1/query_range" || got.GetName() != "prom" || got.GetPort() != "9090" || got.GetParams()["step"] != "60" ||
		got.GetParams()["start"] != "1714557600" || got.GetParams()["query"] != "up" {
		t.Fatalf("proxy request = %+v", got)
	}
	if len(series) != 1 || len(series[0].Points) != 2 || series[0].Points[1].V != 0 || !series[0].Points[0].T.Equal(start) ||
		series[0].Name() != `up{namespace="shop",pod="web-1"}` {
		t.Fatalf("series = %+v", series)
	}

	c = client(t, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"job":"a"},"value":[1714557600.25,"42"]}]}}`, &got)
	r, err := c.Query(t.Context(), "sum(up)", start)
	if err != nil || r.Type != "vector" || r.Series[0].Points[0].V != 42 || r.Series[0].Points[0].T.Nanosecond() != 250_000_000 || got.GetParams()["time"] != "1714557600" {
		t.Fatalf("instant = %+v, %v", r, err)
	}
	r, err = DecodeProm([]byte(`{"status":"success","data":{"resultType":"scalar","result":[1714557600,"3.5"]}}`))
	if err != nil || r.Series[0].Points[0].V != 3.5 {
		t.Fatalf("scalar = %+v, %v", r, err)
	}
	if _, err := DecodeProm([]byte(`{"status":"error","error":"parse error at char 4"}`)); !errdefs.Is(err, errdefs.KindInvalidArgument) || !strings.Contains(err.Error(), "parse error") {
		t.Fatalf("error = %v", err)
	}
	if _, err := DecodeProm([]byte(`<html>`)); err == nil {
		t.Fatal("garbage must fail")
	}
}

func TestLokiAndOversizedResponses(t *testing.T) {
	t.Parallel()
	var got k8stesting.ProxyGetAction
	c := client(t, `{"status":"success","data":{"result":[
		{"stream":{"pod":"web-1"},"values":[["1714557602000000000","second"],["1714557601000000000","first"]]},
		{"stream":{"pod":"web-2"},"values":[["1714557603000000000","third"],["bad","skipped"]]}]}}`, &got)
	lines, err := c.LokiRange(t.Context(), `{namespace="shop"}`, time.Unix(0, 0), time.Unix(1714557700, 0), 100)
	if err != nil || len(lines) != 3 || lines[0].Line != "first" || lines[2].Labels["pod"] != "web-2" || got.GetPath() != "loki/api/v1/query_range" {
		t.Fatalf("loki = %+v, %v", lines, err)
	}
	big := client(t, strings.Repeat("x", maxBody+1), &got)
	if _, err := big.Get(t.Context(), "api/v1/query", nil); !errdefs.Is(err, errdefs.KindInvalidArgument) || !strings.Contains(err.Error(), "narrow the query") {
		t.Fatalf("oversized = %v", err)
	}
}

func TestPodLogs(t *testing.T) {
	t.Parallel()
	lines := ParseTimestamped([]byte("2024-05-01T10:00:00.123456789Z first line\nno timestamp here\n2024-05-01T10:00:01Z   \n2024-05-01T10:00:02Z last\n"),
		map[string]string{"pod": "web"})
	if len(lines) != 3 || lines[0].Line != "first line" || lines[0].T.Nanosecond() != 123456789 || !lines[1].T.IsZero() || lines[2].Line != "last" {
		t.Fatalf("lines = %+v", lines)
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web"}}
	cs := kubefake.NewClientset([]runtime.Object{pod}...)
	got, err := KubeLogs{Kube: cs}.PodLogs(t.Context(), "shop", "web", PodLogOptions{Container: "app", Since: time.Hour})
	if err != nil || len(got) != 1 || got[0].Line != "fake logs" || got[0].Labels["container"] != "app" {
		t.Fatalf("pod logs = %+v, %v", got, err)
	}
}
