package kind

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"sigs.k8s.io/kind/pkg/cluster"
	kindexec "sigs.k8s.io/kind/pkg/exec"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/container"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/execx"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/provider"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/telemetry"
)

const (
	clusterLabel = "io.x-k8s.kind.cluster"
	roleLabel    = "io.x-k8s.kind.role"
	certsDir     = "/etc/containerd/certs.d"
)

// Provider runs labs on kind.
type Provider struct {
	Engine container.Engine
	Exec   execx.Runner
	Log    *slog.Logger
	// ReadyTimeout bounds waiting for the control plane during creation (default 5m).
	ReadyTimeout time.Duration
	// DirectEgress makes the nodes' containerd bypass any HTTP proxy that the
	// container engine injected into them (see registry.DetectEgress).
	DirectEgress bool
}

var _ provider.Provider = (*Provider)(nil)

// New returns a kind provider for the given container engine.
func New(engine container.Engine, run execx.Runner, log *slog.Logger) *Provider {
	if log == nil {
		log = telemetry.Discard()
	}
	return &Provider{Engine: engine, Exec: run, Log: log}
}

// Name implements provider.Provider.
func (p *Provider) Name() string { return "kind" }

func (p *Provider) cli() string { return string(p.Engine) }

func (p *Provider) kind(progress provider.Progress) *cluster.Provider {
	opts := []cluster.ProviderOption{cluster.ProviderWithLogger(newLogger(p.Log, progress))}
	if p.Engine == container.EnginePodman {
		opts = append(opts, cluster.ProviderWithPodman())
	} else {
		opts = append(opts, cluster.ProviderWithDocker())
	}
	return cluster.NewProvider(opts...)
}

// Create implements provider.Provider. kind cannot be interrupted once it
// starts; if ctx ends first, creation continues in the background and a later
// `hangar up` (or `hangar destroy`) reconciles the result.
func (p *Provider) Create(ctx context.Context, spec provider.ClusterSpec, progress provider.Progress) error {
	cfg, err := BuildConfig(spec)
	if err != nil {
		return errdefs.Wrap(errdefs.KindInvalidArgument, err)
	}
	for _, m := range spec.Mirrors {
		if err := m.Validate(); err != nil {
			return errdefs.Wrap(errdefs.KindInvalidArgument, err)
		}
	}
	timeout := p.ReadyTimeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	// kind copies the proxy environment into the nodes; make sure hangar's own
	// cluster-internal hosts bypass the proxy there.
	extendNoProxy(os.Getenv, os.Setenv, spec.NoProxy)
	kp := p.kind(progress)
	done := make(chan error, 1)
	go func() {
		done <- kp.Create(spec.Name,
			cluster.CreateWithV1Alpha4Config(cfg),
			cluster.CreateWithNodeImage(NodeImage(spec.KubernetesVersion)),
			cluster.CreateWithKubeconfigPath(spec.Kubeconfig),
			cluster.CreateWithWaitForReady(timeout),
			cluster.CreateWithDisplayUsage(false),
			cluster.CreateWithDisplaySalutation(false),
		)
	}()
	select {
	case err := <-done:
		if err != nil {
			return p.classify("creating kind cluster "+spec.Name, err)
		}
	case <-ctx.Done():
		return errdefs.WithHint(fmt.Errorf("creating kind cluster %s: %w", spec.Name, ctx.Err()),
			"kind finishes creating nodes in the background; run 'hangar up' again to continue or 'hangar destroy' to clean up")
	}
	if len(spec.Mirrors) > 0 {
		return p.ConfigureMirrors(ctx, spec.Name, spec.Mirrors)
	}
	return nil
}

// classify maps kind failures to actionable errors. err must be the raw
// error from kind (not yet wrapped), so the failing command's output can be
// recovered and its most relevant line shown to the user.
func (p *Provider) classify(prefix string, err error) error {
	detail := ""
	if rerr := kindexec.RunErrorForError(err); rerr != nil {
		p.Log.Debug("kind command failed", "command", rerr.Command, "output", string(rerr.Output))
		detail = keyLine(rerr.Output)
	}
	if detail != "" && !strings.Contains(err.Error(), detail) {
		err = fmt.Errorf("%s: %w (%s)", prefix, err, detail)
	} else {
		err = fmt.Errorf("%s: %w", prefix, err)
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "already exist"):
		return errdefs.WithHint(errdefs.Wrap(errdefs.KindAlreadyExists, err), "run 'hangar destroy' to remove the old cluster first")
	case strings.Contains(msg, "Cannot connect to the Docker daemon"), strings.Contains(msg, "unable to connect to Podman"):
		return errdefs.WithHint(errdefs.Wrap(errdefs.KindFailedPrecondition, err), "start your container engine; 'hangar doctor' shows how")
	case strings.Contains(msg, "error getting credentials"):
		return errdefs.WithHint(errdefs.Wrap(errdefs.KindFailedPrecondition, err),
			"a credential helper in ~/.docker/config.json failed (e.g. gcloud not logged in); log in, or set REGISTRY_AUTH_FILE to a file without helpers")
	case strings.Contains(msg, "failed to pull image"), strings.Contains(msg, "ensuring node image"):
		return errdefs.WithHint(errdefs.Wrap(errdefs.KindUnavailable, err), "check network or proxy access to registry-1.docker.io")
	case strings.Contains(msg, "port is already allocated"), strings.Contains(msg, "address already in use"):
		return errdefs.WithHint(errdefs.Wrap(errdefs.KindConflict, err), "another process uses the gateway ports; set spec.ports in hangar.yaml")
	default:
		return errdefs.WithHint(err, "re-run with -v for kind's logs; small engine VMs are a common cause ('hangar doctor')")
	}
}

// Delete implements provider.Provider. Deleting a missing cluster succeeds.
func (p *Provider) Delete(_ context.Context, name, kubeconfig string) error {
	if err := p.kind(nil).Delete(name, kubeconfig); err != nil {
		return p.classify("deleting kind cluster "+name, err)
	}
	if kubeconfig != "" {
		if err := os.Remove(kubeconfig); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// ExportKubeconfig implements provider.Provider.
func (p *Provider) ExportKubeconfig(_ context.Context, name, path string) error {
	if err := p.kind(nil).ExportKubeConfig(name, path, false); err != nil {
		return p.classify("exporting kubeconfig for "+name, err)
	}
	return os.Chmod(path, 0o600)
}

// Status implements provider.Provider by listing the node containers.
func (p *Provider) Status(ctx context.Context, name string) (provider.Status, error) {
	args := []string{"ps", "-a", "--filter", "label=" + clusterLabel + "=" + name, "--format"}
	if p.Engine == container.EnginePodman {
		args = append(args, "json")
	} else {
		args = append(args, "{{json .}}")
	}
	res, err := p.Exec.Run(ctx, execx.Cmd{Name: p.cli(), Args: args})
	if err != nil {
		return provider.Status{}, p.classify("listing nodes of "+name, err)
	}
	nodes, err := parsePS(p.Engine, res.Stdout)
	if err != nil {
		return provider.Status{}, err
	}
	return provider.Status{Exists: len(nodes) > 0, Nodes: nodes}, nil
}

// Stop implements provider.Provider.
func (p *Provider) Stop(ctx context.Context, name string) error {
	st, err := p.Status(ctx, name)
	if err != nil {
		return err
	}
	if !st.Exists {
		return errdefs.Newf(errdefs.KindNotFound, "cluster %s does not exist", name)
	}
	var running []string
	for _, n := range st.Nodes {
		if n.State == provider.NodeRunning || n.State == provider.NodePaused {
			running = append(running, n.Name)
		}
	}
	if len(running) == 0 {
		return nil
	}
	_, err = p.Exec.Run(ctx, execx.Cmd{Name: p.cli(), Args: append([]string{"stop", "--time", "15"}, running...)})
	if err != nil {
		return p.classify("stopping "+name, err)
	}
	return nil
}

// Start implements provider.Provider: control planes first, then workers.
func (p *Provider) Start(ctx context.Context, name string) error {
	st, err := p.Status(ctx, name)
	if err != nil {
		return err
	}
	if !st.Exists {
		return errdefs.Newf(errdefs.KindNotFound, "cluster %s does not exist", name)
	}
	for _, n := range st.Nodes {
		p.liftPIDsLimit(ctx, n.Name)
	}
	for _, role := range []string{"control-plane", "worker"} {
		var names []string
		for _, n := range st.Nodes {
			if n.Role == role && n.State != provider.NodeRunning {
				names = append(names, n.Name)
			}
		}
		if len(names) == 0 {
			continue
		}
		if _, err := p.Exec.Run(ctx, execx.Cmd{Name: p.cli(), Args: append([]string{"start"}, names...)}); err != nil {
			return p.classify("starting "+role+" nodes of "+name, err)
		}
	}
	return nil
}

// ConfigureMirrors implements provider.Provider by writing containerd
// hosts.toml files on every node (containerd picks them up without a
// restart) and applying the egress policy (which may restart containerd).
// It also lifts the container engine's process limit from the nodes, since it
// runs on every 'hangar up'.
func (p *Provider) ConfigureMirrors(ctx context.Context, name string, mirrors []provider.Mirror) error {
	st, err := p.Status(ctx, name)
	if err != nil {
		return err
	}
	for _, m := range mirrors {
		if err := m.Validate(); err != nil {
			return errdefs.Wrap(errdefs.KindInvalidArgument, err)
		}
	}
	for _, n := range st.Nodes {
		p.liftPIDsLimit(ctx, n.Name)
		for _, m := range mirrors {
			dir := path.Join(certsDir, m.Registry)
			// The directory is passed as a positional argument, never interpolated into the script.
			_, err := p.Exec.Run(ctx, execx.Cmd{
				Name:  p.cli(),
				Args:  []string{"exec", "-i", n.Name, "sh", "-c", `mkdir -p "$1" && cat > "$1/hosts.toml"`, "sh", dir},
				Stdin: strings.NewReader(HostsTOML(m)),
			})
			if err != nil {
				return p.classify("configuring mirror for "+m.Registry+" on "+n.Name, err)
			}
		}
		if err := p.configureEgress(ctx, n.Name); err != nil {
			return err
		}
	}
	return nil
}

// liftPIDsLimit removes the container engine's process limit from a node.
// Podman caps every container at 2048 processes by default, and a kind node
// runs the processes of all its pods: a busy lab reaches the cap, and the
// node then fails to start pods and threads ("failed to create new OS
// thread") and flaps between Ready and NotReady. It is best effort: a failure
// is logged with the manual fix.
func (p *Provider) liftPIDsLimit(ctx context.Context, node string) {
	res, err := p.Exec.Run(ctx, execx.Cmd{Name: p.cli(), Args: []string{"inspect", "--format", "{{.HostConfig.PidsLimit}}", node}})
	if err != nil {
		p.Log.Debug("could not read the node's process limit", "node", node, "err", err)
		return
	}
	limit, err := strconv.ParseInt(strings.TrimSpace(string(res.Stdout)), 10, 64)
	if err != nil || limit <= 0 {
		return // unlimited: 0, -1 or unset
	}
	if _, err := p.Exec.Run(ctx, execx.Cmd{Name: p.cli(), Args: []string{"update", "--pids-limit=-1", node}}); err != nil {
		p.Log.Warn("the node is limited to a few thousand processes, so busy labs can fail to start pods; "+
			"set pids_limit = 0 under [containers] in containers.conf and recreate the lab",
			"node", node, "limit", limit, "err", err)
		return
	}
	p.Log.Info("lifted the node's process limit", "node", node, "previous", limit)
}

// egressDropIn makes containerd ignore the HTTP proxy that kind copies from
// the node's environment into systemd's DefaultEnvironment. Podman injects
// its VM's proxy into every container, so without this, image pulls that the
// caches don't cover crawl through the proxy even in direct egress mode.
const egressDropIn = `# Written by hangar: lab egress is direct, so image pulls bypass the HTTP proxy.
[Service]
UnsetEnvironment=HTTP_PROXY HTTPS_PROXY http_proxy https_proxy`

// egressScript converges the drop-in and restarts containerd only when it
// changes. $1 is "direct" or "proxy"; the drop-in arrives on stdin. A node
// counts as proxied when its PID 1 has a proxy, which the drop-in never
// changes, so repeated runs are no-ops.
const egressScript = `f=/etc/systemd/system/containerd.service.d/hangar-egress.conf
want="$(cat)"
if [ "$1" = direct ] && tr '\0' '\n' < /proc/1/environ | grep -qiE '^https?_proxy=.'; then
  [ "$(cat "$f" 2>/dev/null)" = "$want" ] && exit 0
  mkdir -p "${f%/*}" && printf '%s\n' "$want" > "$f"
elif [ -e "$f" ]; then
  rm -f "$f"
else
  exit 0
fi
systemctl daemon-reload && systemctl restart containerd && echo restarted`

func (p *Provider) configureEgress(ctx context.Context, node string) error {
	mode := "proxy"
	if p.DirectEgress {
		mode = "direct"
	}
	res, err := p.Exec.Run(ctx, execx.Cmd{
		Name:  p.cli(),
		Args:  []string{"exec", "-i", node, "sh", "-c", egressScript, "sh", mode},
		Stdin: strings.NewReader(egressDropIn),
	})
	if err != nil {
		return p.classify("configuring image pull egress on "+node, err)
	}
	if strings.Contains(string(res.Stdout), "restarted") {
		p.Log.Info("restarted containerd for the new egress mode", "node", node, "egress", mode)
	}
	return nil
}

func parsePS(engine container.Engine, out []byte) ([]provider.Node, error) {
	var nodes []provider.Node
	if engine == container.EnginePodman {
		var items []struct {
			Names  []string          `json:"Names"`
			State  string            `json:"State"`
			Labels map[string]string `json:"Labels"`
		}
		if s := strings.TrimSpace(string(out)); s != "" && s != "null" {
			if err := json.Unmarshal(out, &items); err != nil {
				return nil, fmt.Errorf("parsing podman ps output: %w", err)
			}
		}
		for _, it := range items {
			if len(it.Names) == 0 {
				continue
			}
			nodes = append(nodes, provider.Node{Name: it.Names[0], Role: it.Labels[roleLabel], State: nodeState(it.State)})
		}
	} else {
		for line := range strings.SplitSeq(string(out), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			var it struct {
				Names  string `json:"Names"`
				State  string `json:"State"`
				Labels string `json:"Labels"`
			}
			if err := json.Unmarshal([]byte(line), &it); err != nil {
				return nil, fmt.Errorf("parsing docker ps output: %w", err)
			}
			nodes = append(nodes, provider.Node{Name: it.Names, Role: labelValue(it.Labels, roleLabel), State: nodeState(it.State)})
		}
	}
	slices.SortFunc(nodes, func(a, b provider.Node) int {
		if a.Role != b.Role {
			if a.Role == "control-plane" {
				return -1
			}
			if b.Role == "control-plane" {
				return 1
			}
		}
		return strings.Compare(a.Name, b.Name)
	})
	return nodes, nil
}

// keyLine picks the most informative line of command output: the last line
// mentioning an error, else the last non-empty line.
func keyLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); strings.Contains(strings.ToLower(l), "error") {
			return truncateLine(l)
		}
	}
	if n := len(lines); n > 0 {
		return truncateLine(strings.TrimSpace(lines[n-1]))
	}
	return ""
}

func truncateLine(s string) string {
	const maxLen = 240
	if len(s) > maxLen {
		return s[:maxLen] + "…"
	}
	return s
}

func labelValue(labels, key string) string {
	for kv := range strings.SplitSeq(labels, ",") {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			return v
		}
	}
	return ""
}

// extendNoProxy appends hosts to NO_PROXY/no_proxy, which kind forwards to the
// nodes. It does so even when hangar has no proxy configured: container
// engines can inject one anyway (Podman copies its VM's proxy settings, Docker
// the proxies in ~/.docker/config.json), and kind's explicit NO_PROXY then
// takes precedence over the injected one.
func extendNoProxy(getenv func(string) string, setenv func(string, string) error, hosts []string) {
	if len(hosts) == 0 {
		return
	}
	for _, k := range []string{"NO_PROXY", "no_proxy"} {
		current := getenv(k)
		entries := map[string]bool{}
		for e := range strings.SplitSeq(current, ",") {
			entries[strings.TrimSpace(e)] = true
		}
		var add []string
		for _, h := range hosts {
			if !entries[h] {
				add = append(add, h)
			}
		}
		if len(add) == 0 {
			continue
		}
		v := strings.Join(add, ",")
		if current != "" {
			v = current + "," + v
		}
		_ = setenv(k, v)
	}
}

func nodeState(s string) provider.NodeState {
	switch strings.ToLower(s) {
	case "running":
		return provider.NodeRunning
	case "exited", "created", "stopped", "dead", "configured":
		return provider.NodeStopped
	case "paused":
		return provider.NodePaused
	default:
		return provider.NodeOther
	}
}
