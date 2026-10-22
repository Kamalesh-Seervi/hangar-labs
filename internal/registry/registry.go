// Package registry runs hangar's image registries on the container engine: a
// local push registry and pull-through caches for public registries. They are
// shared by all labs and persist across lab re-creation, so re-creating a lab
// does not re-download every image.
package registry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/container"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/execx"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/provider"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/telemetry"
)

// Image is the CNCF Distribution registry, pinned by digest.
const Image = "docker.io/library/registry:3.1.2@sha256:ddf754342cfc8acc51a56d5d0ab6af06826461864460636d8bd5c546dab2a7b8"

// Network is the container network kind clusters use.
const Network = "kind"

// LocalName and LocalPort identify the local push registry. Push images to
// localhost:5001/<name> and reference them the same way in pods.
const (
	LocalName = "hangar-registry"
	LocalPort = 5001
	LocalHost = "localhost:5001"
)

const (
	labelManaged   = "dev.hangar.managed"
	labelComponent = "dev.hangar.component"
	labelEgress    = "dev.hangar.egress"
	internalPort   = 5000
)

// Egress modes for the pull-through caches.
const (
	// EgressProxy fetches upstream images through the host's HTTP proxy.
	EgressProxy = "proxy"
	// EgressDirect connects to registries directly, ignoring proxy settings.
	EgressDirect = "direct"
)

// Upstream is a public registry to cache.
type Upstream struct {
	Registry string `json:"registry"`
	Remote   string `json:"remote"`
}

// DefaultUpstreams covers where Kubernetes ecosystem images live.
var DefaultUpstreams = []Upstream{
	{Registry: "docker.io", Remote: "https://registry-1.docker.io"},
	{Registry: "ghcr.io", Remote: "https://ghcr.io"},
	{Registry: "quay.io", Remote: "https://quay.io"},
	{Registry: "registry.k8s.io", Remote: "https://registry.k8s.io"},
	{Registry: "gcr.io", Remote: "https://gcr.io"}, // Knative, Tekton and Google's emulators
}

// Component is one registry container.
type Component struct {
	Name     string `json:"name"`
	Registry string `json:"registry"`
	Remote   string `json:"remote,omitempty"`
	HostPort int    `json:"hostPort,omitempty"`
	Exists   bool   `json:"exists"`
	Running  bool   `json:"running"`
}

// Endpoint is the registry URL as seen from cluster nodes.
func (c Component) Endpoint() string { return "http://" + c.Name + ":" + strconv.Itoa(internalPort) }

// Manager creates and inspects registry containers.
type Manager struct {
	Engine    container.Engine
	Exec      execx.Runner
	Log       *slog.Logger
	Getenv    func(string) string
	Upstreams []Upstream
	// Egress selects how caches reach upstream registries (default EgressProxy,
	// which behaves like a plain container when no proxy is configured).
	Egress string
}

// New returns a manager with the default upstreams.
func New(engine container.Engine, run execx.Runner, log *slog.Logger, getenv func(string) string) *Manager {
	if log == nil {
		log = telemetry.Discard()
	}
	return &Manager{Engine: engine, Exec: run, Log: log, Getenv: getenv, Upstreams: DefaultUpstreams}
}

// MirrorName returns the container name of the cache for a registry.
func MirrorName(registry string) string {
	return "hangar-mirror-" + strings.NewReplacer(".", "-", ":", "-").Replace(registry)
}

// Components lists the desired registry containers.
func (m *Manager) Components() []Component {
	comps := make([]Component, 0, 1+len(m.Upstreams))
	comps = append(comps, Component{Name: LocalName, Registry: LocalHost, HostPort: LocalPort})
	for _, u := range m.Upstreams {
		comps = append(comps, Component{Name: MirrorName(u.Registry), Registry: u.Registry, Remote: u.Remote})
	}
	return comps
}

// Mirrors returns the node mirror configuration for all components.
func (m *Manager) Mirrors() []provider.Mirror {
	comps := m.Components()
	out := make([]provider.Mirror, 0, len(comps))
	for _, c := range comps {
		out = append(out, provider.Mirror{Registry: c.Registry, Endpoint: c.Endpoint()})
	}
	return out
}

// Ensure makes every registry container exist, run and join the kind network,
// and returns the node mirror configuration. The network must already exist
// (kind creates it with the first cluster).
func (m *Manager) Ensure(ctx context.Context) ([]provider.Mirror, error) {
	if _, err := m.run(ctx, "network", "inspect", Network); err != nil {
		if isMissing(err) {
			return nil, errdefs.Newf(errdefs.KindFailedPrecondition, "container network %q does not exist yet (it is created with the first cluster)", Network)
		}
		return nil, err
	}
	for _, c := range m.Components() {
		if err := m.ensure(ctx, c); err != nil {
			return nil, err
		}
	}
	return m.Mirrors(), nil
}

func (m *Manager) egress() string {
	if m.Egress == EgressDirect {
		return EgressDirect
	}
	return EgressProxy
}

func (m *Manager) ensure(ctx context.Context, c Component) error {
	exists, running, egress, err := m.inspectFull(ctx, c.Name)
	if err != nil {
		return err
	}
	if exists && c.Remote != "" && egress != m.egress() {
		// The egress mode changed: re-create the cache (its volume, and so the
		// cached images, survive).
		m.Log.Info("re-creating registry cache for new egress mode", "name", c.Name, "egress", m.egress())
		if _, err := m.run(ctx, "rm", "-f", c.Name); err != nil && !isMissing(err) {
			return fmt.Errorf("removing %s: %w", c.Name, err)
		}
		exists, running = false, false
	}
	switch {
	case !exists:
		m.Log.Info("creating registry container", "name", c.Name, "registry", c.Registry)
		if _, err := m.run(ctx, m.runArgs(c)...); err != nil {
			return fmt.Errorf("creating %s: %w", c.Name, err)
		}
		return nil // created directly on the network
	case !running:
		if _, err := m.run(ctx, "start", c.Name); err != nil {
			return fmt.Errorf("starting %s: %w", c.Name, err)
		}
	}
	// Re-attach in case the network was re-created since the container was.
	if _, err := m.run(ctx, "network", "connect", Network, c.Name); err != nil && !alreadyConnected(err) {
		return fmt.Errorf("connecting %s to network %s: %w", c.Name, Network, err)
	}
	return nil
}

func (m *Manager) runArgs(c Component) []string {
	component := "mirror"
	if c.Remote == "" {
		component = "registry"
	}
	args := []string{
		"run", "-d", "--restart=always", "--name", c.Name, "--network", Network,
		"--label", labelManaged + "=true", "--label", labelComponent + "=" + component,
		"--label", labelEgress + "=" + m.egress(),
		"-v", c.Name + ":/var/lib/registry",
		"-e", "REGISTRY_STORAGE_DELETE_ENABLED=true",
	}
	if m.egress() == EgressDirect && m.Engine == container.EnginePodman {
		args = append(args, "--http-proxy=false") // podman otherwise injects the VM's proxy settings
	}
	if c.HostPort != 0 {
		// Loopback only: the registry has no authentication.
		args = append(args, "-p", "127.0.0.1:"+strconv.Itoa(c.HostPort)+":"+strconv.Itoa(internalPort))
	}
	if c.Remote != "" {
		args = append(args, "-e", "REGISTRY_PROXY_REMOTEURL="+c.Remote)
		if m.egress() == EgressProxy {
			args = append(args, m.proxyEnv()...)
		}
	}
	return append(args, Image)
}

// proxyEnv passes the host's proxy settings to the caches, which fetch from the internet.
func (m *Manager) proxyEnv() []string {
	if m.Getenv == nil {
		return nil
	}
	var out []string
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY"} {
		v := m.Getenv(k)
		if v == "" {
			v = m.Getenv(strings.ToLower(k))
		}
		if v != "" {
			out = append(out, "-e", k+"="+v)
		}
	}
	return out
}

// Status reports every component's container state.
func (m *Manager) Status(ctx context.Context) ([]Component, error) {
	comps := m.Components()
	for i := range comps {
		exists, running, err := m.inspect(ctx, comps[i].Name)
		if err != nil {
			return nil, err
		}
		comps[i].Exists, comps[i].Running = exists, running
	}
	return comps, nil
}

// Remove deletes the registry containers; purge also deletes cached images.
func (m *Manager) Remove(ctx context.Context, purge bool) error {
	var errs []error
	for _, c := range m.Components() {
		if _, err := m.run(ctx, "rm", "-f", c.Name); err != nil && !isMissing(err) {
			errs = append(errs, err)
		}
		if purge {
			if _, err := m.run(ctx, "volume", "rm", c.Name); err != nil && !isMissing(err) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) inspect(ctx context.Context, name string) (exists, running bool, err error) {
	exists, running, _, err = m.inspectFull(ctx, name)
	return exists, running, err
}

func (m *Manager) inspectFull(ctx context.Context, name string) (exists, running bool, egress string, err error) {
	// "container inspect": a plain inspect also matches the cache volume of
	// the same name, which outlives a removed container.
	out, err := m.run(ctx, "container", "inspect", "--format", `{{.State.Running}} {{index .Config.Labels "`+labelEgress+`"}}`, name)
	if err != nil {
		if isMissing(err) {
			return false, false, "", nil
		}
		return false, false, "", fmt.Errorf("inspecting %s: %w", name, err)
	}
	first, rest, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
	running = first == "true"
	egress = EgressProxy // containers created before egress labels behaved like proxy mode
	if label := strings.TrimSpace(rest); label != "" && label != "<no value>" {
		egress = label
	}
	return true, running, egress, nil
}

func (m *Manager) run(ctx context.Context, args ...string) ([]byte, error) {
	res, err := m.Exec.Run(ctx, execx.Cmd{Name: string(m.Engine), Args: args})
	return res.Stdout, err
}

func isMissing(err error) bool {
	var ee *execx.ExitError
	if !errors.As(err, &ee) {
		return false
	}
	msg := strings.ToLower(string(ee.Result.Stderr))
	return strings.Contains(msg, "no such") || strings.Contains(msg, "not found")
}

func alreadyConnected(err error) bool {
	var ee *execx.ExitError
	if !errors.As(err, &ee) {
		return false
	}
	msg := strings.ToLower(string(ee.Result.Stderr))
	return strings.Contains(msg, "already exists") || strings.Contains(msg, "already connected")
}
