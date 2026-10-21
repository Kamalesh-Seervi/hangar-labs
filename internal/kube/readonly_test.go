package kube

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
)

type closeTracker struct {
	io.Reader
	closed atomic.Bool
}

func (c *closeTracker) Close() error { c.closed.Store(true); return nil }

func TestReadOnlyTransportDecisions(t *testing.T) {
	t.Parallel()
	var reached atomic.Int32
	next := roundTripFunc(func(*http.Request) (*http.Response, error) {
		reached.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}")), Header: http.Header{}}, nil
	})
	strict := NewReadOnlyTransport(next, ReadOnlyOptions{Target: "work-ocp"})
	withPF := NewReadOnlyTransport(next, ReadOnlyOptions{Target: "work-ocp", AllowPortForward: true})

	cases := []struct {
		name    string
		rt      http.RoundTripper
		method  string
		path    string
		header  map[string]string
		allowed bool
	}{
		{"list pods", strict, "GET", "/api/v1/namespaces/shop/pods", nil, true},
		{"get pod", strict, "GET", "/api/v1/namespaces/shop/pods/orders-1", nil, true},
		{"pod logs", strict, "GET", "/api/v1/namespaces/shop/pods/orders-1/log", nil, true},
		{"watch", strict, "GET", "/apis/apps/v1/namespaces/shop/deployments", nil, true},
		{"legacy watch", strict, "GET", "/api/v1/watch/namespaces/shop/pods", nil, true},
		{"discovery", strict, "GET", "/apis", nil, true},
		{"version", strict, "HEAD", "/version", nil, true},
		{"namespace object", strict, "GET", "/api/v1/namespaces/shop", nil, true},
		{"service proxy GET", strict, "GET", "/api/v1/namespaces/monitoring/services/prometheus:9090/proxy/api/v1/query", nil, true},
		{"access review", strict, "POST", "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", nil, true},
		{"rules review", strict, "POST", "/apis/authorization.k8s.io/v1/namespaces/shop/selfsubjectrulesreviews", nil, true},
		{"whoami", strict, "POST", "/apis/authentication.k8s.io/v1/selfsubjectreviews", nil, true},
		{"port-forward allowed", withPF, "POST", "/api/v1/namespaces/monitoring/pods/prom-0/portforward", nil, true},

		{"create pod", strict, "POST", "/api/v1/namespaces/shop/pods", nil, false},
		{"patch deployment", strict, "PATCH", "/apis/apps/v1/namespaces/shop/deployments/orders", nil, false},
		{"server-side dry run", strict, "PATCH", "/apis/apps/v1/namespaces/shop/deployments/orders?dryRun=All&fieldManager=hangar", nil, false},
		{"update", strict, "PUT", "/api/v1/namespaces/shop/configmaps/cfg", nil, false},
		{"delete namespace", strict, "DELETE", "/api/v1/namespaces/shop", nil, false},
		{"delete collection", strict, "DELETE", "/api/v1/namespaces/shop/pods", nil, false},
		{"scale", strict, "PUT", "/apis/apps/v1/namespaces/shop/deployments/orders/scale", nil, false},
		{"evict", strict, "POST", "/api/v1/namespaces/shop/pods/orders-1/eviction", nil, false},
		{"token request", strict, "POST", "/api/v1/namespaces/shop/serviceaccounts/default/token", nil, false},
		{"namespace finalize", strict, "PUT", "/api/v1/namespaces/shop/finalize", nil, false},
		{"exec via SPDY", strict, "POST", "/api/v1/namespaces/shop/pods/orders-1/exec", nil, false},
		{"exec via websocket GET", strict, "GET", "/api/v1/namespaces/shop/pods/orders-1/exec", map[string]string{"Upgrade": "websocket", "Connection": "Upgrade"}, false},
		{"attach", strict, "GET", "/api/v1/namespaces/shop/pods/orders-1/attach", nil, false},
		{"port-forward denied", strict, "POST", "/api/v1/namespaces/monitoring/pods/prom-0/portforward", nil, false},
		{"node proxy GET", strict, "GET", "/api/v1/nodes/worker-1/proxy/pods", nil, false},
		{"service proxy POST", strict, "POST", "/api/v1/namespaces/shop/services/orders:80/proxy/admin", nil, false},
		{"service proxy upgrade", strict, "GET", "/api/v1/namespaces/shop/services/orders:80/proxy/ws", map[string]string{"Upgrade": "websocket"}, false},
		{"legacy proxy path", strict, "GET", "/api/v1/proxy/namespaces/shop/services/orders/", nil, false},
		{"dot-dot traversal", strict, "GET", "/api/v1/namespaces/shop/pods/x/../orders-1/exec", nil, false},
		{"double slash", strict, "GET", "/api/v1//namespaces/shop/pods", nil, false},
		{"self review with name", strict, "POST", "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews/x", nil, false},
		{"other group review", strict, "POST", "/apis/evil.example.com/v1/selfsubjectaccessreviews", nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			before := reached.Load()
			body := &closeTracker{Reader: strings.NewReader("{}")}
			req, err := http.NewRequestWithContext(t.Context(), c.method, "https://cluster.example:6443"+c.path, body)
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range c.header {
				req.Header.Set(k, v)
			}
			resp, err := c.rt.RoundTrip(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			if c.allowed {
				if err != nil || reached.Load() != before+1 {
					t.Fatalf("expected allowed, err = %v", err)
				}
				return
			}
			if !errdefs.Is(err, errdefs.KindPermissionDenied) || reached.Load() != before {
				t.Fatalf("expected denial, err = %v", err)
			}
			if !strings.Contains(err.Error(), "work-ocp") {
				t.Fatalf("error should name the target: %v", err)
			}
			if !body.closed.Load() {
				t.Fatal("request body must be closed on denial")
			}
		})
	}
}

func TestParseAPIPath(t *testing.T) {
	t.Parallel()
	cases := map[string]apiRequest{
		"/version":                          {},
		"/apis/apps":                        {},
		"/apis/apps/v1":                     {group: "apps", version: "v1"},
		"/api/v1/namespaces":                {isResource: true, version: "v1", resource: "namespaces"},
		"/api/v1/namespaces/a":              {isResource: true, version: "v1", resource: "namespaces", name: "a"},
		"/api/v1/namespaces/a/status":       {isResource: true, version: "v1", resource: "namespaces", name: "a", subresource: "status"},
		"/api/v1/namespaces/a/pods":         {isResource: true, version: "v1", namespace: "a", resource: "pods"},
		"/api/v1/namespaces/a/pods/p/log":   {isResource: true, version: "v1", namespace: "a", resource: "pods", name: "p", subresource: "log"},
		"/apis/apps/v1/deployments":         {isResource: true, group: "apps", version: "v1", resource: "deployments"},
		"/api/v1/nodes/n/proxy/metrics":     {isResource: true, version: "v1", resource: "nodes", name: "n", subresource: "proxy"},
		"/api/v1/watch/namespaces/a/pods/p": {isResource: true, version: "v1", namespace: "a", resource: "pods", name: "p"},
	}
	for p, want := range cases {
		if got := parseAPIPath(p); got != want {
			t.Errorf("parseAPIPath(%q) = %+v, want %+v", p, got, want)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func writeKubeconfig(t *testing.T, server string) string {
	t.Helper()
	cfg := `apiVersion: v1
kind: Config
clusters:
- name: lab
  cluster: {server: "` + server + `", insecure-skip-tls-verify: true}
- name: prod
  cluster: {server: "` + server + `", insecure-skip-tls-verify: true}
users:
- name: u
  user: {token: test-token}
contexts:
- name: kind-hangar-dev
  context: {cluster: lab, user: u}
- name: prod-ro
  context: {cluster: prod, user: u}
current-context: kind-hangar-dev
`
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestConnectEndToEndReadOnly(t *testing.T) {
	t.Parallel()
	var writes atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes.Add(1)
		}
		if !strings.HasPrefix(r.UserAgent(), "hangar/") {
			t.Errorf("user agent = %q", r.UserAgent())
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/version":
			_, _ = io.WriteString(w, `{"gitVersion":"v1.35.2"}`)
		default:
			_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Success"}`)
		}
	}))
	defer srv.Close()
	kc := writeKubeconfig(t, srv.URL)

	ro, err := Connect(Target{Name: "work-ocp", Kubeconfig: kc, Context: "prod-ro", ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := ro.ServerVersion(t.Context()); err != nil || v != "v1.35.2" {
		t.Fatalf("ServerVersion = %q, %v", v, err)
	}
	if ro.Config.QPS != 10 {
		t.Fatalf("attached targets must use a gentle QPS, got %v", ro.Config.QPS)
	}
	gvr := schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	err = ro.Dynamic.Resource(gvr).Namespace("default").Delete(t.Context(), "x", metav1.DeleteOptions{})
	if !errdefs.Is(err, errdefs.KindPermissionDenied) {
		t.Fatalf("delete through read-only clients: %v", err)
	}
	_, err = ro.Kube.CoreV1().Namespaces().Create(t.Context(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "x"}}, metav1.CreateOptions{})
	if !errdefs.Is(err, errdefs.KindPermissionDenied) {
		t.Fatalf("typed create must be refused on a read-only target: %v", err)
	}
	if writes.Load() != 0 {
		t.Fatalf("%d write request(s) reached the server", writes.Load())
	}

	rw, err := Connect(Target{Name: "dev", Kubeconfig: kc})
	if err != nil {
		t.Fatal(err)
	}
	if err := rw.Dynamic.Resource(gvr).Namespace("default").Delete(t.Context(), "x", metav1.DeleteOptions{}); err != nil {
		t.Fatalf("lab clients must be able to write: %v", err)
	}
	if writes.Load() != 1 {
		t.Fatalf("writes = %d", writes.Load())
	}
}

func TestConnectErrors(t *testing.T) {
	t.Parallel()
	kc := writeKubeconfig(t, "https://127.0.0.1:1")
	if _, err := Connect(Target{Kubeconfig: kc, Context: "missing"}); !errdefs.Is(err, errdefs.KindFailedPrecondition) || len(errdefs.Hints(err)) == 0 {
		t.Fatalf("missing context err = %v", err)
	}
	c, err := Connect(Target{Kubeconfig: kc})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ServerVersion(t.Context()); !errdefs.IsTransient(err) {
		t.Fatalf("unreachable API server must be transient, got %v (kind %v)", err, errdefs.KindOf(err))
	}
}
