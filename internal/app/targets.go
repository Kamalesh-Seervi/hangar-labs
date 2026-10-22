package app

import (
	"context"
	"slices"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/kube"
)

// AttachInput describes a cluster to attach.
type AttachInput struct {
	Context    string
	Kubeconfig string
	DataPolicy config.DataPolicy
}

// AttachResult reports what Attach found.
type AttachResult struct {
	Version string `json:"version"`
	// Partial is set when hangar cannot list pods in all namespaces, so
	// scans will be incomplete.
	Partial bool `json:"partial"`
}

// attachTimeout bounds the connection check of Attach.
const attachTimeout = 20 * time.Second

// Attach checks that a kubeconfig context answers (read-only) and records it
// as an attached cluster.
func (a *App) Attach(ctx context.Context, name string, in AttachInput) (AttachResult, error) {
	if in.Context == "" {
		return AttachResult{}, errdefs.WithHint(errdefs.New(errdefs.KindInvalidArgument, "a kubeconfig context is required"), "list contexts with 'kubectl config get-contexts'")
	}
	if in.DataPolicy == "" {
		in.DataPolicy = config.DataPolicyLocalOnly
	}
	if !config.ValidName(name) {
		return AttachResult{}, errdefs.WithHint(errdefs.Newf(errdefs.KindInvalidArgument, "invalid cluster name %q", name),
			"use lowercase letters, digits and dashes, e.g. prod or staging")
	}
	clients, err := kube.Connect(kube.Target{Name: name, Kubeconfig: in.Kubeconfig, Context: in.Context, ReadOnly: true})
	if err != nil {
		return AttachResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, attachTimeout)
	defer cancel()
	ver, err := clients.ServerVersion(ctx)
	if err != nil {
		return AttachResult{}, err
	}
	res := AttachResult{Version: ver}
	if _, err := clients.Kube.CoreV1().Pods("").List(ctx, metav1.ListOptions{Limit: 1}); err != nil {
		a.Log.Warn("cannot list pods in all namespaces; scans will be partial", "err", err)
		res.Partial = true
	}
	if _, err := a.cfg.Update(func(c *config.Config) error {
		if c.Targets == nil {
			c.Targets = map[string]config.TargetConfig{}
		}
		c.Targets[name] = config.TargetConfig{Context: in.Context, Kubeconfig: in.Kubeconfig, DataPolicy: in.DataPolicy}
		return nil
	}); err != nil {
		return AttachResult{}, err
	}
	return res, nil
}

// Detach forgets an attached cluster.
func (a *App) Detach(name string) error {
	_, err := a.cfg.Update(func(c *config.Config) error {
		if _, ok := c.Targets[name]; !ok {
			return errdefs.Newf(errdefs.KindNotFound, "attached cluster %q not found", name)
		}
		delete(c.Targets, name)
		return nil
	})
	return err
}

// SetTargetPolicy changes an attached cluster's data policy.
func (a *App) SetTargetPolicy(name string, policy config.DataPolicy) error {
	_, err := a.cfg.Update(func(c *config.Config) error {
		t, ok := c.Targets[name]
		if !ok {
			return errdefs.Newf(errdefs.KindNotFound, "attached cluster %q not found", name)
		}
		t.DataPolicy = policy
		c.Targets[name] = t
		return nil
	})
	return err
}

// KubeContext is one context of a kubeconfig.
type KubeContext struct {
	Name      string `json:"name"`
	Cluster   string `json:"cluster"`
	User      string `json:"user"`
	Namespace string `json:"namespace,omitempty"`
	Current   bool   `json:"current"`
}

// KubeContexts lists the contexts of a kubeconfig file (default: $KUBECONFIG
// or ~/.kube/config), sorted by name.
func KubeContexts(kubeconfig string) ([]KubeContext, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfig != "" {
		rules.ExplicitPath = kubeconfig
	}
	cfg, err := rules.Load()
	if err != nil {
		return nil, errdefs.WithHint(errdefs.Wrap(errdefs.KindFailedPrecondition, err), "check the kubeconfig path")
	}
	out := make([]KubeContext, 0, len(cfg.Contexts))
	for name, c := range cfg.Contexts {
		out = append(out, KubeContext{Name: name, Cluster: c.Cluster, User: c.AuthInfo, Namespace: c.Namespace, Current: name == cfg.CurrentContext})
	}
	slices.SortFunc(out, func(x, y KubeContext) int {
		switch {
		case x.Name < y.Name:
			return -1
		case x.Name > y.Name:
			return 1
		}
		return 0
	})
	return out, nil
}
