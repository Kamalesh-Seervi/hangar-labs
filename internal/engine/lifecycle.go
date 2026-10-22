package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/lab"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/provider"
)

// Stop pauses a lab's cluster to free CPU and memory. Data is kept.
func (e *Engine) Stop(ctx context.Context, name string, rep Reporter) error {
	l, err := e.lock(ctx, name, "down")
	if err != nil {
		return err
	}
	defer func() { _ = l.Unlock() }()
	rec, prov, err := e.recordAndProvider(ctx, name)
	if err != nil {
		return err
	}
	rep.Info("cluster", "stopping "+rec.ClusterName)
	if err := prov.Stop(ctx, rec.ClusterName); err != nil {
		return err
	}
	return e.d.Store.SetStatus(ctx, name, lab.StatusStopped, "")
}

// Resume starts a stopped lab and waits for the API server.
func (e *Engine) Resume(ctx context.Context, name string, rep Reporter) error {
	l, err := e.lock(ctx, name, "resume")
	if err != nil {
		return err
	}
	defer func() { _ = l.Unlock() }()
	rec, prov, err := e.recordAndProvider(ctx, name)
	if err != nil {
		return err
	}
	rep.Info("cluster", "starting "+rec.ClusterName)
	if err := prov.Start(ctx, rec.ClusterName); err != nil {
		return err
	}
	if err := prov.ExportKubeconfig(ctx, rec.ClusterName, rec.Kubeconfig); err != nil {
		return err
	}
	cl, err := e.d.Connect(rec.Kubeconfig)
	if err != nil {
		return err
	}
	if err := e.waitAPI(ctx, cl, rep); err != nil {
		return err
	}
	e.warnClockSkew(ctx, cl, rep)
	status := lab.StatusReady
	mods, err := e.d.Store.Modules(ctx, name)
	if err != nil {
		return err
	}
	for _, m := range mods {
		if m.Status != lab.ModuleInstalled {
			status = lab.StatusDegraded
		}
	}
	return e.d.Store.SetStatus(ctx, name, status, "")
}

// Destroy deletes a lab's cluster and local state. Shared registries and
// their caches are kept.
func (e *Engine) Destroy(ctx context.Context, name string, rep Reporter) error {
	l, err := e.lock(ctx, name, "destroy")
	if err != nil {
		return err
	}
	defer func() { _ = l.Unlock() }()
	rec, prov, err := e.recordAndProvider(ctx, name)
	if err != nil {
		return err
	}
	_ = e.d.Store.SetStatus(ctx, name, lab.StatusDestroying, "")
	rep.Info("cluster", "deleting "+rec.ClusterName)
	if err := prov.Delete(ctx, rec.ClusterName, rec.Kubeconfig); err != nil {
		_ = e.d.Store.SetStatus(context.WithoutCancel(ctx), name, lab.StatusFailed, err.Error())
		return err
	}
	if err := e.files(name).Remove(); err != nil {
		return fmt.Errorf("removing lab files: %w", err)
	}
	return e.d.Store.Delete(ctx, name)
}

// Kubeconfig returns the lab's kubeconfig path, exporting it again from
// the cluster when the file is gone (a cleaned temporary directory, a
// deleted state directory), so one missing file does not strand a lab.
func (e *Engine) Kubeconfig(ctx context.Context, rec lab.Record) (string, error) {
	if _, err := os.Stat(rec.Kubeconfig); !errors.Is(err, fs.ErrNotExist) {
		return rec.Kubeconfig, nil // present, or an error the client reports better
	}
	prov, err := e.d.Provider(blueprint.Provider(rec.Provider))
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(rec.Kubeconfig), 0o700); err != nil {
		return "", err
	}
	if err := prov.ExportKubeconfig(ctx, rec.ClusterName, rec.Kubeconfig); err != nil {
		return "", errdefs.WithHint(fmt.Errorf("the kubeconfig of lab %s is missing and could not be restored: %w", rec.Name, err),
			"check the cluster with 'hangar status', or start it with 'hangar resume'")
	}
	e.d.Log.Info("restored the missing kubeconfig", "lab", rec.Name, "path", rec.Kubeconfig)
	return rec.Kubeconfig, nil
}

// connect connects to a lab's cluster, restoring a missing kubeconfig.
func (e *Engine) connect(ctx context.Context, rec lab.Record) (Cluster, error) {
	path, err := e.Kubeconfig(ctx, rec)
	if err != nil {
		return nil, err
	}
	return e.d.Connect(path)
}

func (e *Engine) recordAndProvider(ctx context.Context, name string) (lab.Record, provider.Provider, error) {
	rec, err := e.d.Store.Get(ctx, name)
	if err != nil {
		return lab.Record{}, nil, err
	}
	prov, err := e.d.Provider(blueprint.Provider(rec.Provider))
	return rec, prov, err
}

// Endpoint is a published lab URL.
type Endpoint struct {
	Module string `json:"module"`
	Name   string `json:"name"`
	// Ref is the shortest name `hangar open/creds` resolve to this endpoint.
	Ref            string `json:"ref"`
	Title          string `json:"title"`
	URL            string `json:"url"`
	HasCredentials bool   `json:"hasCredentials"`
	Ready          bool   `json:"ready"`
}

// LabStatus is everything `hangar status` shows.
type LabStatus struct {
	Lab       lab.Record         `json:"lab"`
	Cluster   provider.Status    `json:"cluster"`
	Modules   []lab.ModuleRecord `json:"modules"`
	Endpoints []Endpoint         `json:"endpoints"`
	Missing   []string           `json:"missing,omitempty"`
	// ClusterMissing is set when the lab's cluster no longer exists (its
	// containers were removed, or the container engine was reset).
	ClusterMissing bool `json:"clusterMissing,omitempty"`
	// ClockSkewSeconds is how far the cluster's clock is ahead of this
	// machine's (negative: behind), when it exceeds ClockSkewTolerance;
	// ClockWarning then explains the effects and the fix.
	ClockSkewSeconds int64  `json:"clockSkewSeconds,omitempty"`
	ClockWarning     string `json:"clockWarning,omitempty"`
}

// Status reports a lab's recorded state, its cluster and its endpoints.
func (e *Engine) Status(ctx context.Context, name string) (LabStatus, error) {
	rec, prov, err := e.recordAndProvider(ctx, name)
	if err != nil {
		return LabStatus{}, err
	}
	st := LabStatus{Lab: rec}
	if cs, err := prov.Status(ctx, rec.ClusterName); err == nil {
		st.Cluster = cs
		st.ClusterMissing = !cs.Exists && rec.Status != lab.StatusCreating && rec.Status != lab.StatusDestroying
		if cs.Running() {
			// connect also refreshes a missing or stale kubeconfig.
			if cl, err := e.connect(ctx, rec); err == nil {
				if skew := clockSkew(ctx, cl); skew != 0 {
					st.ClockSkewSeconds, st.ClockWarning = int64(skew/time.Second), e.clockWarning(ctx, skew)
				}
			}
		}
	}
	mods, err := e.d.Store.Modules(ctx, name)
	if err != nil {
		return LabStatus{}, err
	}
	names := make([]string, 0, len(mods))
	for n := range mods {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		st.Modules = append(st.Modules, mods[n])
	}
	st.Endpoints = e.Endpoints(rec, mods)
	if sel, err := e.d.Catalog.Resolve(&rec.Spec); err == nil {
		for _, n := range sel.Names() {
			if _, ok := mods[n]; !ok {
				st.Missing = append(st.Missing, n)
			}
		}
	}
	return st, nil
}

// Endpoints lists the URLs of a lab's installed modules.
func (e *Engine) Endpoints(rec lab.Record, mods map[string]lab.ModuleRecord) []Endpoint {
	var out []Endpoint
	for _, m := range e.d.Catalog.Modules() {
		mr, ok := mods[m.Name()]
		if !ok {
			continue
		}
		values := rec.Spec.Spec.Modules[m.Name()].Values
		for i := range m.Spec.Endpoints {
			ep := &m.Spec.Endpoints[i]
			if !ep.Enabled(values) {
				continue
			}
			out = append(out, Endpoint{
				Module: m.Name(), Name: ep.Name, Title: ep.Title,
				URL:            URL(ep.Host, rec.Spec.Spec.Domain, rec.HTTPSPort) + ep.Path,
				HasCredentials: ep.Credentials != nil,
				Ready:          mr.Status == lab.ModuleInstalled,
			})
		}
	}
	AssignRefs(out)
	return out
}

// AssignRefs gives each endpoint the shortest name FindEndpoint resolves to
// it: the module name, else the endpoint name, else "module/endpoint".
func AssignRefs(eps []Endpoint) {
	for i := range eps {
		eps[i].Ref = eps[i].Module + "/" + eps[i].Name
		for _, q := range []string{eps[i].Module, eps[i].Name} {
			if m, err := FindEndpoint(eps, q); err == nil && m.Module == eps[i].Module && m.Name == eps[i].Name {
				eps[i].Ref = q
				break
			}
		}
	}
}

// URL builds the browser URL of a lab host.
func URL(host, domain string, httpsPort int) string {
	u := "https://" + host + "." + domain
	if httpsPort != 0 && httpsPort != 443 {
		u += ":" + strconv.Itoa(httpsPort)
	}
	return u
}

// FindEndpoint resolves a user-supplied name ("grafana", "argocd" or
// "kube-prometheus-stack/prometheus") to an endpoint.
func FindEndpoint(eps []Endpoint, query string) (Endpoint, error) {
	var matches []Endpoint
	for _, ep := range eps {
		if query == ep.Module+"/"+ep.Name || query == ep.Name || query == ep.Module {
			matches = append(matches, ep)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		var names []string
		for _, ep := range eps {
			names = append(names, ep.Name)
		}
		return Endpoint{}, errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "no endpoint %q in this lab", query),
			"available: "+joinOrNone(names))
	default:
		var names []string
		for _, m := range matches {
			names = append(names, m.Module+"/"+m.Name)
		}
		return Endpoint{}, errdefs.WithHint(errdefs.Newf(errdefs.KindInvalidArgument, "%q is ambiguous", query),
			"use one of: "+joinOrNone(names))
	}
}

func joinOrNone(s []string) string {
	if len(s) == 0 {
		return "none"
	}
	return strings.Join(s, ", ")
}

// Credentials reads an endpoint's login from its Kubernetes Secret.
func (e *Engine) Credentials(ctx context.Context, name string, ep Endpoint) (user, password string, err error) {
	rec, err := e.d.Store.Get(ctx, name)
	if err != nil {
		return "", "", err
	}
	m, err := e.d.Catalog.Module(ep.Module)
	if err != nil {
		return "", "", err
	}
	var creds *struct{ user, secret, ns, userKey, passKey string }
	for _, x := range m.Spec.Endpoints {
		if x.Name == ep.Name && x.Credentials != nil {
			c := x.Credentials
			ns := c.Namespace
			if ns == "" {
				ns = m.Spec.Namespace
			}
			creds = &struct{ user, secret, ns, userKey, passKey string }{c.Username, c.Secret, ns, c.UsernameKey, c.PasswordKey}
		}
	}
	if creds == nil {
		return "", "", errdefs.Newf(errdefs.KindNotFound, "%s/%s has no login", ep.Module, ep.Name)
	}
	cl, err := e.connect(ctx, rec)
	if err != nil {
		return "", "", err
	}
	data, err := cl.SecretData(ctx, creds.ns, creds.secret)
	if err != nil {
		return "", "", err
	}
	user = creds.user
	if creds.userKey != "" {
		user = string(data[creds.userKey])
	}
	return user, string(data[creds.passKey]), nil
}
