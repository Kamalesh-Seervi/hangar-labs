package kind

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/kind/pkg/apis/config/v1alpha4"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/container"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/execx"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/provider"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/telemetry"
)

func spec() provider.ClusterSpec {
	return provider.ClusterSpec{Name: "hangar-dev", ControlPlanes: 1, Workers: 2, HTTPPort: 8080, HTTPSPort: 8443}
}

func TestBuildConfig(t *testing.T) {
	t.Parallel()
	cfg, err := BuildConfig(spec())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Name != "hangar-dev" || len(cfg.Nodes) != 3 || cfg.Networking.APIServerAddress != "127.0.0.1" {
		t.Fatalf("cfg = %+v", cfg)
	}
	cp := cfg.Nodes[0]
	if cp.Role != v1alpha4.ControlPlaneRole || cp.Labels[IngressLabel] != "true" || len(cp.ExtraPortMappings) != 2 {
		t.Fatalf("control plane = %+v", cp)
	}
	pm := cp.ExtraPortMappings[1]
	if pm.ContainerPort != provider.GatewayHTTPSNodePort || pm.HostPort != 8443 || pm.ListenAddress != "127.0.0.1" {
		t.Fatalf("https mapping = %+v", pm)
	}
	if cfg.Nodes[1].Role != v1alpha4.WorkerRole || len(cfg.Nodes[1].ExtraPortMappings) != 0 {
		t.Fatalf("worker = %+v", cfg.Nodes[1])
	}
	if len(cfg.ContainerdConfigPatches) != 1 || !strings.Contains(cfg.ContainerdConfigPatches[0], "/etc/containerd/certs.d") {
		t.Fatalf("containerd patches = %v", cfg.ContainerdConfigPatches)
	}

	ha := spec()
	ha.ControlPlanes, ha.Workers = 3, 0
	cfg, err = BuildConfig(ha)
	if err != nil || len(cfg.Nodes) != 3 || len(cfg.Nodes[1].ExtraPortMappings) != 0 {
		t.Fatalf("HA config = %+v, %v", cfg, err)
	}
	for _, bad := range []provider.ClusterSpec{
		{Name: "x", ControlPlanes: 2, HTTPPort: 1, HTTPSPort: 2},
		{Name: "x", ControlPlanes: 1, Workers: -1, HTTPPort: 1, HTTPSPort: 2},
		{Name: "x", ControlPlanes: 1, HTTPPort: 8080, HTTPSPort: 8080},
	} {
		if _, err := BuildConfig(bad); err == nil {
			t.Errorf("BuildConfig(%+v) must fail", bad)
		}
	}
}

func TestNodeImage(t *testing.T) {
	t.Parallel()
	if NodeImage("") != DefaultNodeImage || !strings.Contains(DefaultNodeImage, "@sha256:") {
		t.Fatalf("default image %q must be pinned by digest", DefaultNodeImage)
	}
	if NodeImage("1.35.2") != "kindest/node:v1.35.2" || NodeImage("v1.36.0") != "kindest/node:v1.36.0" {
		t.Fatal("version images")
	}
}

func TestHostsTOML(t *testing.T) {
	t.Parallel()
	got := HostsTOML(provider.Mirror{Registry: "docker.io", Endpoint: "http://hangar-registry:5000"})
	want := "server = \"https://registry-1.docker.io\"\n\n[host.\"http://hangar-registry:5000\"]\n  capabilities = [\"pull\", \"resolve\"]\n"
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if !strings.HasPrefix(HostsTOML(provider.Mirror{Registry: "ghcr.io", Endpoint: "x"}), `server = "https://ghcr.io"`) {
		t.Fatal("non-docker registries use their own host as upstream")
	}
}

const (
	dockerPS = `{"Labels":"io.x-k8s.kind.cluster=hangar-dev,io.x-k8s.kind.role=worker","Names":"hangar-dev-worker2","State":"exited","Status":"Exited (0) 1 minute ago"}
{"Labels":"io.x-k8s.kind.role=control-plane,io.x-k8s.kind.cluster=hangar-dev","Names":"hangar-dev-control-plane","State":"running","Status":"Up 3 minutes"}
{"Labels":"io.x-k8s.kind.cluster=hangar-dev,io.x-k8s.kind.role=worker","Names":"hangar-dev-worker","State":"paused","Status":"Up 3 minutes (Paused)"}
`
	podmanPS = `[{"Names":["hangar-dev-worker"],"State":"running","Labels":{"io.x-k8s.kind.cluster":"hangar-dev","io.x-k8s.kind.role":"worker"}},
{"Names":["hangar-dev-control-plane"],"State":"exited","Labels":{"io.x-k8s.kind.cluster":"hangar-dev","io.x-k8s.kind.role":"control-plane"}}]`
)

var (
	dockerPSLine = execx.Line("docker", "ps", "-a", "--filter", "label=io.x-k8s.kind.cluster=hangar-dev", "--format", "{{json .}}")
	podmanPSLine = execx.Line("podman", "ps", "-a", "--filter", "label=io.x-k8s.kind.cluster=hangar-dev", "--format", "json")
)

func TestParsePS(t *testing.T) {
	t.Parallel()
	nodes, err := parsePS(container.EngineDocker, []byte(dockerPS))
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.Node{
		{Name: "hangar-dev-control-plane", Role: "control-plane", State: provider.NodeRunning},
		{Name: "hangar-dev-worker", Role: "worker", State: provider.NodePaused},
		{Name: "hangar-dev-worker2", Role: "worker", State: provider.NodeStopped},
	}
	if !slices.Equal(nodes, want) {
		t.Fatalf("docker nodes = %+v", nodes)
	}
	nodes, err = parsePS(container.EnginePodman, []byte(podmanPS))
	if err != nil || len(nodes) != 2 || nodes[0].Role != "control-plane" || nodes[0].State != provider.NodeStopped {
		t.Fatalf("podman nodes = %+v, %v", nodes, err)
	}
	if nodes, err := parsePS(container.EnginePodman, []byte("[]")); err != nil || len(nodes) != 0 {
		t.Fatal("empty podman output")
	}
	if _, err := parsePS(container.EngineDocker, []byte("not json")); err == nil {
		t.Fatal("garbage must fail")
	}
}

func newTestProvider(f *execx.Fake, engine container.Engine) *Provider {
	return New(engine, f, telemetry.Discard())
}

func pidsLine(cli, node string) string {
	return execx.Line(cli, "inspect", "--format", "{{.HostConfig.PidsLimit}}", node)
}

// unlimited scripts Docker's answer for nodes without a process limit.
func unlimited(f *execx.Fake, cli string, nodes ...string) *execx.Fake {
	for _, n := range nodes {
		f.On(pidsLine(cli, n), execx.FakeResponse{Stdout: "<nil>\n"})
	}
	return f
}

func TestStatusStopStart(t *testing.T) {
	t.Parallel()
	f := execx.NewFake().Installed("docker").
		On(dockerPSLine, execx.FakeResponse{Stdout: dockerPS}).
		On(execx.Line("docker", "stop", "--time", "15", "hangar-dev-control-plane", "hangar-dev-worker"), execx.FakeResponse{}).
		On(execx.Line("docker", "start", "hangar-dev-worker", "hangar-dev-worker2"), execx.FakeResponse{})
	unlimited(f, "docker", "hangar-dev-worker2", "hangar-dev-control-plane", "hangar-dev-worker")
	p := newTestProvider(f, container.EngineDocker)
	st, err := p.Status(t.Context(), "hangar-dev")
	if err != nil || !st.Exists || st.Running() || len(st.Nodes) != 3 {
		t.Fatalf("status = %+v, %v", st, err)
	}
	if err := p.Stop(t.Context(), "hangar-dev"); err != nil {
		t.Fatalf("stop: %v (calls %v)", err, f.Calls())
	}
	if err := p.Start(t.Context(), "hangar-dev"); err != nil {
		t.Fatalf("start: %v (calls %v)", err, f.Calls())
	}
	for _, c := range f.Calls() {
		if strings.Contains(c, " update ") {
			t.Errorf("unlimited nodes must not be updated: %s", c)
		}
	}
}

func TestStartOrdersControlPlaneFirst(t *testing.T) {
	t.Parallel()
	f := execx.NewFake().Installed("podman").
		On(podmanPSLine, execx.FakeResponse{Stdout: podmanPS}).
		On(execx.Line("podman", "start", "hangar-dev-control-plane"), execx.FakeResponse{})
	for _, n := range []string{"hangar-dev-worker", "hangar-dev-control-plane"} {
		f.On(pidsLine("podman", n), execx.FakeResponse{Stdout: "2048\n"}).
			On(execx.Line("podman", "update", "--pids-limit=-1", n), execx.FakeResponse{})
	}
	if err := newTestProvider(f, container.EnginePodman).Start(t.Context(), "hangar-dev"); err != nil {
		t.Fatalf("start: %v (calls %v)", err, f.Calls())
	}
	calls := f.Calls()
	if calls[len(calls)-1] != execx.Line("podman", "start", "hangar-dev-control-plane") {
		t.Fatalf("calls = %v", calls)
	}
	// Limits are lifted before the nodes start, so they never apply.
	if !slices.Contains(calls, execx.Line("podman", "update", "--pids-limit=-1", "hangar-dev-control-plane")) {
		t.Fatalf("the stopped node's process limit was not lifted: %v", calls)
	}
}

func TestLiftPIDsLimit(t *testing.T) {
	t.Parallel()
	node := "hangar-dev-control-plane"
	update := execx.Line("podman", "update", "--pids-limit=-1", node)
	for _, tc := range []struct {
		name      string
		inspect   execx.FakeResponse
		update    *execx.FakeResponse
		wantCalls int
	}{
		{"default podman limit", execx.FakeResponse{Stdout: "2048\n"}, &execx.FakeResponse{}, 2},
		{"already unlimited", execx.FakeResponse{Stdout: "-1\n"}, nil, 1},
		{"no limit set", execx.FakeResponse{Stdout: "0\n"}, nil, 1},
		{"inspect fails", execx.FakeResponse{ExitCode: 125, Stderr: "no such container"}, nil, 1},
		{"update fails", execx.FakeResponse{Stdout: "4096"}, &execx.FakeResponse{ExitCode: 125, Stderr: "unknown flag: --pids-limit"}, 2},
	} {
		f := execx.NewFake().Installed("podman").On(pidsLine("podman", node), tc.inspect)
		if tc.update != nil {
			f.On(update, *tc.update)
		}
		newTestProvider(f, container.EnginePodman).liftPIDsLimit(t.Context(), node)
		if calls := f.Calls(); len(calls) != tc.wantCalls || (tc.update != nil && calls[1] != update) {
			t.Errorf("%s: calls = %v", tc.name, calls)
		}
	}
}

func TestMissingCluster(t *testing.T) {
	t.Parallel()
	f := execx.NewFake().Installed("docker").On(dockerPSLine, execx.FakeResponse{Stdout: ""})
	p := newTestProvider(f, container.EngineDocker)
	st, err := p.Status(t.Context(), "hangar-dev")
	if err != nil || st.Exists {
		t.Fatalf("status = %+v, %v", st, err)
	}
	if err := p.Stop(t.Context(), "hangar-dev"); !errdefs.IsNotFound(err) {
		t.Fatalf("stop missing = %v", err)
	}
}

func TestConfigureMirrors(t *testing.T) {
	t.Parallel()
	ps := `{"Labels":"io.x-k8s.kind.role=control-plane","Names":"hangar-dev-control-plane","State":"running"}`
	script := `mkdir -p "$1" && cat > "$1/hosts.toml"`
	execLine := func(node, reg string) string {
		return execx.Line("docker", "exec", "-i", node, "sh", "-c", script, "sh", "/etc/containerd/certs.d/"+reg)
	}
	egressLine := func(node, mode string) string {
		return execx.Line("docker", "exec", "-i", node, "sh", "-c", egressScript, "sh", mode)
	}
	f := execx.NewFake().Installed("docker").
		On(dockerPSLine, execx.FakeResponse{Stdout: ps}).
		On(execLine("hangar-dev-control-plane", "docker.io"), execx.FakeResponse{}).
		On(execLine("hangar-dev-control-plane", "ghcr.io"), execx.FakeResponse{}).
		On(egressLine("hangar-dev-control-plane", "proxy"), execx.FakeResponse{}).
		On(egressLine("hangar-dev-control-plane", "direct"), execx.FakeResponse{Stdout: "restarted\n"})
	unlimited(f, "docker", "hangar-dev-control-plane")
	p := newTestProvider(f, container.EngineDocker)
	mirrors := []provider.Mirror{{Registry: "docker.io", Endpoint: "http://hangar-mirror:5000"}, {Registry: "ghcr.io", Endpoint: "http://hangar-mirror:5001"}}
	if err := p.ConfigureMirrors(t.Context(), "hangar-dev", mirrors); err != nil {
		t.Fatalf("%v (calls %v)", err, f.Calls())
	}
	inputs := f.Inputs()
	if !strings.Contains(inputs[2], "registry-1.docker.io") || !strings.Contains(inputs[3], "hangar-mirror:5001") {
		t.Fatalf("hosts.toml inputs = %q", inputs)
	}
	if calls := f.Calls(); !strings.HasSuffix(calls[len(calls)-1], " sh proxy") || !strings.Contains(inputs[4], "UnsetEnvironment=HTTP_PROXY HTTPS_PROXY") {
		t.Fatalf("egress call = %q, input %q", calls[len(calls)-1], inputs[4])
	}
	// Direct egress is applied even when there are no caches.
	p.DirectEgress = true
	if err := p.ConfigureMirrors(t.Context(), "hangar-dev", nil); err != nil {
		t.Fatal(err)
	}
	if calls := f.Calls(); !strings.HasSuffix(calls[len(calls)-1], " sh direct") {
		t.Fatalf("direct egress call = %q", calls[len(calls)-1])
	}
	bad := []provider.Mirror{{Registry: "../../etc", Endpoint: "x"}}
	if err := p.ConfigureMirrors(t.Context(), "hangar-dev", bad); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("unsafe registry err = %v", err)
	}
}

func TestClassify(t *testing.T) {
	t.Parallel()
	p := newTestProvider(execx.NewFake(), container.EngineDocker)
	cases := map[string]errdefs.Kind{
		`node(s) already exist for a cluster with the name "hangar-dev"`: errdefs.KindAlreadyExists,
		"Cannot connect to the Docker daemon at unix:///x":               errdefs.KindFailedPrecondition,
		"failed to pull image \"kindest/node:v1.37.0\"":                  errdefs.KindUnavailable,
		"Bind for 127.0.0.1:8080 failed: port is already allocated":      errdefs.KindConflict,
		"Error: error getting credentials - err: exit status 1, out: ``": errdefs.KindFailedPrecondition,
	}
	for msg, kind := range cases {
		err := p.classify("creating kind cluster hangar-dev", errors.New(msg))
		if errdefs.KindOf(err) != kind || len(errdefs.Hints(err)) == 0 {
			t.Errorf("classify(%q) = %v (%v)", msg, errdefs.KindOf(err), err)
		}
	}
	if len(errdefs.Hints(p.classify("x", errors.New("kubeadm init failed")))) == 0 {
		t.Error("unknown failures still get a hint")
	}
}

func TestLoggerAdapter(t *testing.T) {
	t.Parallel()
	var got []string
	l := newLogger(telemetry.Discard(), func(m string) { got = append(got, m) })
	l.V(0).Infof(" • %s  ...\n", "Ensuring node image (kindest/node:v1.37.0) 🖼")
	l.V(0).Infof(" ✓ %s\n", "Ensuring node image (kindest/node:v1.37.0) 🖼")
	l.V(0).Infof(" • %s  ...\n", "Ensuring node image (kindest/node:v1.37.0) 🖼")
	l.V(0).Info(" • Starting control-plane 🕹️  ...")
	l.V(1).Info("debug noise")
	l.Warn("a warning")
	want := []string{"Ensuring node image (kindest/node:v1.37.0)", "Starting control-plane"}
	if !slices.Equal(got, want) {
		t.Fatalf("progress = %q", got)
	}
	if s := cleanStatus(" \x1b[32m✓\x1b[0m Writing configuration 📜\n"); s != "Writing configuration" {
		t.Fatalf("cleanStatus = %q", s)
	}
}

func TestExtendNoProxy(t *testing.T) {
	t.Parallel()
	env := map[string]string{"HTTPS_PROXY": "http://proxy:83", "NO_PROXY": "localhost,.corp"}
	get := func(k string) string { return env[k] }
	set := func(k, v string) error { env[k] = v; return nil }
	extendNoProxy(get, set, []string{"hangar-registry", "localhost", ".svc"})
	if env["NO_PROXY"] != "localhost,.corp,hangar-registry,.svc" || env["no_proxy"] != "hangar-registry,localhost,.svc" {
		t.Fatalf("env = %v", env)
	}
	extendNoProxy(get, set, []string{"hangar-registry"})
	if env["NO_PROXY"] != "localhost,.corp,hangar-registry,.svc" {
		t.Fatalf("entries must not be duplicated: %v", env["NO_PROXY"])
	}
	// Engines may inject a proxy into nodes even when hangar has none set.
	clean := map[string]string{}
	extendNoProxy(func(k string) string { return clean[k] }, func(k, v string) error { clean[k] = v; return nil }, []string{"x", ".svc"})
	if clean["NO_PROXY"] != "x,.svc" || clean["no_proxy"] != "x,.svc" {
		t.Fatalf("without a proxy NO_PROXY must still be set: %v", clean)
	}
}

func TestKeyLine(t *testing.T) {
	t.Parallel()
	out := []byte("Trying to pull docker.io/kindest/node...\nError: error getting credentials - err: exit status 1\nmore noise\n")
	if got := keyLine(out); got != "Error: error getting credentials - err: exit status 1" {
		t.Fatalf("keyLine = %q", got)
	}
	if got := keyLine([]byte("just a line\n")); got != "just a line" {
		t.Fatalf("keyLine fallback = %q", got)
	}
}
