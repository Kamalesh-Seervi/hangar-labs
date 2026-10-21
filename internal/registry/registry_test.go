package registry

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/container"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/execx"
)

var inspectLine = func(name string) string {
	return execx.Line("docker", "container", "inspect", "--format", `{{.State.Running}} {{index .Config.Labels "dev.hangar.egress"}}`, name)
}

func missing() execx.FakeResponse {
	return execx.FakeResponse{Stderr: "Error: No such object: x", ExitCode: 1}
}

func TestComponentsAndMirrors(t *testing.T) {
	t.Parallel()
	m := New(container.EngineDocker, execx.NewFake(), nil, nil)
	names := []string{}
	for _, c := range m.Components() {
		names = append(names, c.Name)
	}
	want := []string{"hangar-registry", "hangar-mirror-docker-io", "hangar-mirror-ghcr-io", "hangar-mirror-quay-io", "hangar-mirror-registry-k8s-io", "hangar-mirror-gcr-io"}
	if !slices.Equal(names, want) {
		t.Fatalf("components = %v", names)
	}
	mirrors := m.Mirrors()
	if mirrors[0].Registry != "localhost:5001" || mirrors[0].Endpoint != "http://hangar-registry:5000" {
		t.Fatalf("local mirror = %+v", mirrors[0])
	}
	for _, mi := range mirrors {
		if err := mi.Validate(); err != nil {
			t.Fatalf("mirror %+v invalid: %v", mi, err)
		}
	}
	if !strings.Contains(Image, "@sha256:") {
		t.Fatal("the registry image must be pinned by digest")
	}
}

func TestEnsureCreatesStartsAndReconnects(t *testing.T) {
	t.Parallel()
	env := map[string]string{"https_proxy": "http://proxy.corp:83", "NO_PROXY": "localhost"}
	f := execx.NewFake().Installed("docker").
		On(execx.Line("docker", "network", "inspect", "kind"), execx.FakeResponse{Stdout: "[]"})
	m := New(container.EngineDocker, f, nil, func(k string) string { return env[k] })
	m.Upstreams = DefaultUpstreams[:2]

	// hangar-registry is missing, the docker.io cache is stopped, the ghcr.io cache runs.
	f.On(inspectLine("hangar-registry"), missing()).
		On(execx.Line("docker", m.runArgs(m.Components()[0])...), execx.FakeResponse{Stdout: "abc\n"}).
		On(inspectLine("hangar-mirror-docker-io"), execx.FakeResponse{Stdout: "false proxy\n"}).
		On(execx.Line("docker", "start", "hangar-mirror-docker-io"), execx.FakeResponse{}).
		On(execx.Line("docker", "network", "connect", "kind", "hangar-mirror-docker-io"), execx.FakeResponse{Stderr: "endpoint with name hangar-mirror-docker-io already exists in network kind", ExitCode: 1}).
		On(inspectLine("hangar-mirror-ghcr-io"), execx.FakeResponse{Stdout: "true <no value>\n"}).
		On(execx.Line("docker", "network", "connect", "kind", "hangar-mirror-ghcr-io"), execx.FakeResponse{})

	mirrors, err := m.Ensure(t.Context())
	if err != nil {
		t.Fatalf("Ensure: %v\ncalls: %v", err, f.Calls())
	}
	if len(mirrors) != 3 {
		t.Fatalf("mirrors = %+v", mirrors)
	}

	local := strings.Join(m.runArgs(m.Components()[0]), " ")
	if !strings.Contains(local, "-p 127.0.0.1:5001:5000") || strings.Contains(local, "REGISTRY_PROXY_REMOTEURL") || strings.Contains(local, "PROXY=") {
		t.Fatalf("local registry args = %s", local)
	}
	cache := strings.Join(m.runArgs(m.Components()[1]), " ")
	for _, want := range []string{"REGISTRY_PROXY_REMOTEURL=https://registry-1.docker.io", "HTTPS_PROXY=http://proxy.corp:83", "NO_PROXY=localhost", "--restart=always", "-v hangar-mirror-docker-io:/var/lib/registry", Image} {
		if !strings.Contains(cache, want) {
			t.Errorf("cache args missing %q: %s", want, cache)
		}
	}
	if strings.Contains(cache, "-p ") {
		t.Errorf("caches must not publish host ports: %s", cache)
	}
}

func TestEnsureRequiresNetwork(t *testing.T) {
	t.Parallel()
	f := execx.NewFake().Installed("docker").
		On(execx.Line("docker", "network", "inspect", "kind"), execx.FakeResponse{Stderr: "Error response from daemon: network kind not found", ExitCode: 1})
	_, err := New(container.EngineDocker, f, nil, nil).Ensure(t.Context())
	if !errdefs.Is(err, errdefs.KindFailedPrecondition) {
		t.Fatalf("err = %v", err)
	}
}

func TestStatusAndRemove(t *testing.T) {
	t.Parallel()
	f := execx.NewFake().Installed("podman")
	m := New(container.EnginePodman, f, nil, nil)
	m.Upstreams = DefaultUpstreams[:1]
	inspect := func(name string) string {
		return execx.Line("podman", "container", "inspect", "--format", `{{.State.Running}} {{index .Config.Labels "dev.hangar.egress"}}`, name)
	}
	f.On(inspect("hangar-registry"), execx.FakeResponse{Stdout: "true"}).
		On(inspect("hangar-mirror-docker-io"), execx.FakeResponse{Stderr: "Error: no such object: x", ExitCode: 125})
	st, err := m.Status(t.Context())
	if err != nil || !st[0].Running || st[1].Exists {
		t.Fatalf("status = %+v, %v", st, err)
	}
	f.On(execx.Line("podman", "rm", "-f", "hangar-registry"), execx.FakeResponse{}).
		On(execx.Line("podman", "volume", "rm", "hangar-registry"), execx.FakeResponse{}).
		On(execx.Line("podman", "rm", "-f", "hangar-mirror-docker-io"), execx.FakeResponse{Stderr: "Error: no such container", ExitCode: 1}).
		On(execx.Line("podman", "volume", "rm", "hangar-mirror-docker-io"), execx.FakeResponse{Stderr: "Error: no such volume", ExitCode: 1})
	if err := m.Remove(t.Context(), true); err != nil {
		t.Fatalf("remove must ignore missing objects: %v", err)
	}
}

func TestDirectEgressRecreatesProxiedCaches(t *testing.T) {
	t.Parallel()
	env := map[string]string{"HTTPS_PROXY": "http://proxy.corp:83"}
	f := execx.NewFake().Installed("podman").
		On(execx.Line("podman", "network", "inspect", "kind"), execx.FakeResponse{Stdout: "[]"})
	m := New(container.EnginePodman, f, nil, func(k string) string { return env[k] })
	m.Upstreams = DefaultUpstreams[:1]
	m.Egress = EgressDirect
	inspect := func(name string) string {
		return execx.Line("podman", "container", "inspect", "--format", `{{.State.Running}} {{index .Config.Labels "dev.hangar.egress"}}`, name)
	}
	cache := m.Components()[1]
	f.On(inspect("hangar-registry"), execx.FakeResponse{Stdout: "true proxy"}).
		On(execx.Line("podman", "network", "connect", "kind", "hangar-registry"), execx.FakeResponse{}).
		On(inspect(cache.Name), execx.FakeResponse{Stdout: "true proxy"}).
		On(execx.Line("podman", "rm", "-f", cache.Name), execx.FakeResponse{}).
		On(execx.Line("podman", m.runArgs(cache)...), execx.FakeResponse{Stdout: "id"})
	if _, err := m.Ensure(t.Context()); err != nil {
		t.Fatalf("Ensure: %v\ncalls: %v", err, f.Calls())
	}
	calls := strings.Join(f.Calls(), "\n")
	if !strings.Contains(calls, "rm -f "+cache.Name) || strings.Contains(calls, "rm -f hangar-registry") {
		t.Fatalf("only the cache (not the local registry) must be re-created:\n%s", calls)
	}
	args := strings.Join(m.runArgs(cache), " ")
	if strings.Contains(args, "PROXY=") || !strings.Contains(args, "--http-proxy=false") || !strings.Contains(args, "dev.hangar.egress=direct") {
		t.Fatalf("direct cache args = %s", args)
	}
}

func TestDetectEgress(t *testing.T) {
	t.Parallel()
	ok := func(context.Context, string, string) (net.Conn, error) {
		c1, c2 := net.Pipe()
		_ = c2.Close()
		return c1, nil
	}
	blocked := func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("i/o timeout") }
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	proxy := map[string]string{"HTTPS_PROXY": "http://proxy.corp:83"}

	if mode, _ := DetectEgress(t.Context(), env(nil), blocked); mode != EgressDirect {
		t.Fatalf("no proxy: %s", mode)
	}
	if mode, _ := DetectEgress(t.Context(), env(proxy), ok); mode != EgressDirect {
		t.Fatalf("proxy + direct works: %s", mode)
	}
	if mode, _ := DetectEgress(t.Context(), env(proxy), blocked); mode != EgressProxy {
		t.Fatalf("proxy + direct blocked: %s", mode)
	}
	forced := map[string]string{"HTTPS_PROXY": "x", EgressEnv: "proxy"}
	if mode, reason := DetectEgress(t.Context(), env(forced), ok); mode != EgressProxy || !strings.Contains(reason, EgressEnv) {
		t.Fatalf("override: %s %s", mode, reason)
	}
}
