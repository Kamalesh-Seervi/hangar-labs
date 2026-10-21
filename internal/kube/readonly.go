package kube

import (
	"net/http"
	"path"
	"strings"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
)

// ReadOnlyOptions configures NewReadOnlyTransport.
type ReadOnlyOptions struct {
	// Target names the cluster in error messages.
	Target string
	// AllowPortForward permits pods/portforward, which hangar uses to reach
	// in-cluster Prometheus, Loki or Tempo when they are not exposed otherwise.
	AllowPortForward bool
}

// NewReadOnlyTransport wraps next so that only non-mutating requests reach the
// cluster. It is the enforcement point for attached clusters: whatever a bug
// or an AI agent asks for, writes, exec/attach and node proxying are refused
// before they leave the process.
func NewReadOnlyTransport(next http.RoundTripper, o ReadOnlyOptions) http.RoundTripper {
	return &readOnlyTransport{next: next, opts: o}
}

type readOnlyTransport struct {
	next http.RoundTripper
	opts ReadOnlyOptions
}

// RoundTrip implements http.RoundTripper.
func (t *readOnlyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if reason := t.deny(req); reason != "" {
		if req.Body != nil {
			_ = req.Body.Close() // RoundTrippers must close the body, even on error
		}
		target := t.opts.Target
		if target == "" {
			target = "this cluster"
		}
		return nil, errdefs.WithHint(
			errdefs.Newf(errdefs.KindPermissionDenied, "hangar refused %s %s on %s: %s", req.Method, req.URL.Path, target, reason),
			"attached clusters are read-only in hangar; make changes in a lab or with your own tools")
	}
	return t.next.RoundTrip(req)
}

// WrappedRoundTripper lets client-go debugging wrappers see the inner transport.
func (t *readOnlyTransport) WrappedRoundTripper() http.RoundTripper { return t.next }

// deny returns why req is refused, or "" when it is allowed.
func (t *readOnlyTransport) deny(req *http.Request) string {
	p := req.URL.Path
	if p == "" {
		p = "/"
	}
	if !isCanonicalPath(p) {
		return "non-canonical request path"
	}
	r := parseAPIPath(p)
	upgrade := req.Header.Get("Upgrade") != "" || strings.Contains(strings.ToLower(req.Header.Get("Connection")), "upgrade")
	safeMethod := req.Method == http.MethodGet || req.Method == http.MethodHead || req.Method == http.MethodOptions

	switch r.subresource {
	case "exec", "attach":
		return "running commands in containers is not allowed"
	case "portforward":
		if r.resource == "pods" && t.opts.AllowPortForward {
			return ""
		}
		return "port-forwarding is not allowed for this target"
	case "proxy":
		switch {
		case r.resource == "nodes":
			return "proxying to kubelets is not allowed"
		case upgrade:
			return "connection upgrades are not allowed"
		case !safeMethod:
			return "only GET requests may be proxied"
		default:
			return ""
		}
	}
	if r.resource == "proxy" { // removed legacy /api/v1/proxy/... paths
		return "legacy proxy paths are not allowed"
	}
	if upgrade {
		return "connection upgrades are not allowed"
	}
	if safeMethod {
		return ""
	}
	if req.Method == http.MethodPost && r.isResource && r.name == "" && r.subresource == "" && isSelfReview(r.group, r.resource) {
		return "" // access reviews create nothing; they answer "can I ...?"
	}
	return "write requests are not allowed"
}

func isCanonicalPath(p string) bool {
	if strings.Contains(p, "//") {
		return false
	}
	trimmed := strings.TrimSuffix(p, "/")
	if trimmed == "" {
		return true
	}
	return path.Clean(trimmed) == trimmed
}

func isSelfReview(group, resource string) bool {
	switch group + "/" + resource {
	case "authorization.k8s.io/selfsubjectaccessreviews",
		"authorization.k8s.io/selfsubjectrulesreviews",
		"authentication.k8s.io/selfsubjectreviews":
		return true
	default:
		return false
	}
}

// apiRequest is the parsed form of a Kubernetes API path.
type apiRequest struct {
	isResource  bool
	group       string
	version     string
	namespace   string
	resource    string
	name        string
	subresource string
}

// parseAPIPath mirrors the API server's request-info parsing for the cases
// that matter to access decisions.
func parseAPIPath(p string) apiRequest {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	var r apiRequest
	var rest []string
	switch {
	case len(parts) >= 2 && parts[0] == "api":
		r.version, rest = parts[1], parts[2:]
	case len(parts) >= 3 && parts[0] == "apis":
		r.group, r.version, rest = parts[1], parts[2], parts[3:]
	default:
		return r // discovery or a non-resource URL such as /version or /healthz
	}
	if len(rest) == 0 {
		return r
	}
	r.isResource = true
	if rest[0] == "watch" { // legacy watch prefix
		rest = rest[1:]
		if len(rest) == 0 {
			return r
		}
	}
	if rest[0] == "namespaces" && len(rest) >= 2 {
		// /namespaces/{name}[/status|/finalize] address the Namespace object itself.
		if len(rest) == 2 || (len(rest) == 3 && (rest[2] == "status" || rest[2] == "finalize")) {
			r.resource, r.name = "namespaces", rest[1]
			if len(rest) == 3 {
				r.subresource = rest[2]
			}
			return r
		}
		r.namespace, rest = rest[1], rest[2:]
	}
	r.resource = rest[0]
	if len(rest) > 1 {
		r.name = rest[1]
	}
	if len(rest) > 2 {
		r.subresource = rest[2]
	}
	return r
}
