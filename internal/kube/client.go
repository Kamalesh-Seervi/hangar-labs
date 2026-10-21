// Package kube is hangar's Kubernetes client layer: connection setup, a
// transport that enforces read-only access to attached clusters, server-side
// apply of manifests, and readiness waiting.
package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/version"
)

// Target identifies a cluster and how hangar may use it.
type Target struct {
	// Name is used in messages (a lab or attached-target name).
	Name string
	// Kubeconfig is a kubeconfig path; empty uses the standard loading rules
	// ($KUBECONFIG, then ~/.kube/config).
	Kubeconfig string
	// Context selects a kubeconfig context; empty uses the current context.
	Context string
	// ReadOnly enforces read-only access at the HTTP transport.
	ReadOnly bool
	// AllowPortForward permits port-forwarding on read-only targets.
	AllowPortForward bool
}

// RESTConfig builds a client configuration for t.
func RESTConfig(t Target) (*rest.Config, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if t.Kubeconfig != "" {
		rules.ExplicitPath = t.Kubeconfig
	}
	overrides := &clientcmd.ConfigOverrides{CurrentContext: t.Context}
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, overrides).ClientConfig()
	if err != nil {
		hint := "check the kubeconfig and context name ('kubectl config get-contexts')"
		if clientcmd.IsEmptyConfig(err) {
			hint = "no kubeconfig found; set KUBECONFIG or create ~/.kube/config"
		}
		return nil, errdefs.WithHint(errdefs.Newf(errdefs.KindFailedPrecondition, "loading kubeconfig for %s: %w", t.display(), err), hint)
	}
	cfg.UserAgent = "hangar/" + version.Get().Version
	cfg.WarningHandlerWithContext = apiWarnings{}
	if t.ReadOnly {
		// Be gentle with clusters hangar does not own.
		cfg.QPS, cfg.Burst = 10, 20
		cfg.Wrap(func(rt http.RoundTripper) http.RoundTripper {
			return NewReadOnlyTransport(rt, ReadOnlyOptions{Target: t.display(), AllowPortForward: t.AllowPortForward})
		})
	} else {
		cfg.QPS, cfg.Burst = 50, 100
	}
	return cfg, nil
}

func (t Target) display() string {
	switch {
	case t.Name != "":
		return t.Name
	case t.Context != "":
		return "context " + t.Context
	case t.Kubeconfig != "":
		return "the cluster in " + t.Kubeconfig
	default:
		return "the current context"
	}
}

// Clients bundles the API clients for one cluster. All of them share a single
// HTTP client, and therefore connection pool and rate limiter.
type Clients struct {
	Target  Target
	Config  *rest.Config
	Kube    kubernetes.Interface
	Dynamic dynamic.Interface
	// Metadata reads object metadata only; hangar uses it for Secrets so
	// their values never leave the cluster.
	Metadata  metadata.Interface
	Discovery discovery.CachedDiscoveryInterface
	Mapper    meta.ResettableRESTMapper
}

// Connect builds clients for t. It does not contact the cluster.
func Connect(t Target) (*Clients, error) {
	cfg, err := RESTConfig(t)
	if err != nil {
		return nil, err
	}
	return NewClients(cfg, t)
}

// NewClients builds clients from an existing configuration.
func NewClients(cfg *rest.Config, t Target) (*Clients, error) {
	hc, err := rest.HTTPClientFor(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating HTTP client: %w", err)
	}
	kc, err := kubernetes.NewForConfigAndClient(cfg, hc)
	if err != nil {
		return nil, err
	}
	dc, err := dynamic.NewForConfigAndClient(cfg, hc)
	if err != nil {
		return nil, err
	}
	mc, err := metadata.NewForConfigAndClient(cfg, hc)
	if err != nil {
		return nil, err
	}
	disc, err := discovery.NewDiscoveryClientForConfigAndClient(cfg, hc)
	if err != nil {
		return nil, err
	}
	cached := memory.NewMemCacheClient(disc)
	return &Clients{
		Target:    t,
		Config:    cfg,
		Kube:      kc,
		Dynamic:   dc,
		Metadata:  mc,
		Discovery: cached,
		Mapper:    restmapper.NewDeferredDiscoveryRESTMapper(cached),
	}, nil
}

// apiWarnings sends API server warnings (deprecations and the like) to the
// debug log instead of printing them to stderr in klog's format.
type apiWarnings struct{}

func (apiWarnings) HandleWarningHeaderWithContext(ctx context.Context, code int, _, text string) {
	if code == 299 && text != "" {
		slog.DebugContext(ctx, "Kubernetes API warning", "warning", text)
	}
}

// ServerTime returns the API server's clock (from the Date header of a
// /version request). Object timestamps come from that clock, so ages must be
// measured against it: a container engine VM's clock can drift hours from
// the host's after the machine sleeps. Without a connection it returns the
// local time.
func (c *Clients) ServerTime(ctx context.Context) time.Time {
	if c.Config == nil {
		return time.Now()
	}
	hc, err := rest.HTTPClientFor(c.Config)
	if err != nil {
		return time.Now()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(c.Config.Host, "/")+"/version", nil)
	if err != nil {
		return time.Now()
	}
	start := time.Now()
	resp, err := hc.Do(req)
	if err != nil {
		return time.Now()
	}
	_ = resp.Body.Close()
	t, err := http.ParseTime(resp.Header.Get("Date"))
	if err != nil {
		return time.Now()
	}
	// The header has one-second resolution and was set mid-request.
	return t.Add(time.Since(start) / 2)
}

// ServerVersion contacts the API server and returns its git version.
func (c *Clients) ServerVersion(ctx context.Context) (string, error) {
	body, err := c.Kube.Discovery().RESTClient().Get().AbsPath("/version").Do(ctx).Raw()
	if err != nil {
		return "", Classify(fmt.Errorf("contacting the API server of %s: %w", c.Target.display(), err))
	}
	var v struct {
		GitVersion string `json:"gitVersion"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return "", fmt.Errorf("decoding /version: %w", err)
	}
	return v.GitVersion, nil
}

// Applier returns a server-side applier for this cluster. Read-only targets
// get an applier whose requests are rejected by the transport.
func (c *Clients) Applier() *Applier {
	return &Applier{Dynamic: c.Dynamic, Mapper: c.Mapper, FieldManager: FieldManager}
}
