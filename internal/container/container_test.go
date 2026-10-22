package container

import (
	"strings"
	"testing"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/execx"
)

// Fixtures below mirror real CLI output (docker 28, colima 0.8, podman 5.8).
const (
	dockerContextsColima = `{"Name":"colima","Description":"colima","DockerEndpoint":"unix:///Users/me/.colima/default/docker.sock","Current":true,"Error":"","ContextType":"moby"}
{"Name":"default","Description":"Current DOCKER_HOST based configuration","DockerEndpoint":"unix:///var/run/docker.sock","Current":false,"Error":"","ContextType":"moby"}
{"Name":"desktop-linux","Description":"Docker Desktop","DockerEndpoint":"unix:///Users/me/.docker/run/docker.sock","Current":false,"Error":"","ContextType":"moby"}`
	dockerInfoDown    = `{"ServerVersion":"","NCPU":0,"MemTotal":0,"ServerErrors":["Cannot connect to the Docker daemon at unix:///Users/me/.colima/default/docker.sock. Is the docker daemon running?"],"ClientInfo":{"Version":"28.0.4"}}`
	dockerInfoRunning = `{"ServerVersion":"28.0.1","NCPU":10,"MemTotal":30064771072,"OSType":"linux","Architecture":"aarch64","OperatingSystem":"Ubuntu 24.04.1 LTS","KernelVersion":"6.8.0-50-generic","CgroupVersion":"2","SecurityOptions":["name=seccomp,profile=builtin","name=cgroupns"],"ClientInfo":{"Version":"28.0.4"}}`
	colimaList        = `{"name":"default","status":"Stopped","arch":"aarch64","cpus":10,"memory":30064771072,"disk":107374182400}`
	podmanMachines    = `[{"Name":"podman-machine-default","Default":false,"Running":false,"CPUs":10,"Memory":"23999807488","VMType":"applehv"}]`
	podmanInfoRunning = `{"host":{"arch":"arm64","os":"linux","kernel":"6.12.5","cpus":6,"memTotal":12000000000,"cgroupVersion":"v2","security":{"rootless":true}},"version":{"Version":"5.8.2"}}`
)

var (
	lineDockerContexts = execx.Line("docker", "context", "ls", "--format", "{{json .}}")
	lineDockerInfo     = execx.Line("docker", "info", "--format", "{{json .}}")
	lineColimaList     = execx.Line("colima", "list", "--json")
	linePodmanInfo     = execx.Line("podman", "info", "--format", "json")
	linePodmanMachines = execx.Line("podman", "machine", "list", "--format", "json")
)

func detector(f *execx.Fake, env map[string]string) *Detector {
	return &Detector{Run: f, GOOS: "darwin", Getenv: func(k string) string { return env[k] }}
}

func TestDetectStoppedColimaUsesConfiguredResources(t *testing.T) {
	t.Parallel()
	f := execx.NewFake().Installed("docker", "colima").
		On(lineDockerContexts, execx.FakeResponse{Stdout: dockerContextsColima}).
		On(lineDockerInfo, execx.FakeResponse{Stdout: dockerInfoDown}).
		On(lineColimaList, execx.FakeResponse{Stdout: colimaList})
	info, all, err := detector(f, nil).Detect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || info.Engine != EngineDocker || info.Provider != ProviderColima || info.Reachable {
		t.Fatalf("info = %+v", info)
	}
	if !strings.Contains(info.Error, "Cannot connect") || info.ClientVersion != "28.0.4" {
		t.Fatalf("error/client not captured: %+v", info)
	}
	if cpus, mem := info.EffectiveResources(); cpus != 10 || mem != 30064771072 {
		t.Fatalf("effective resources = %d, %d", cpus, mem)
	}
	if info.Arch != "arm64" || info.StartHint() != "colima start" {
		t.Fatalf("arch = %q, hint = %q", info.Arch, info.StartHint())
	}
	_, err = detector(f, nil).Require(t.Context())
	if !errdefs.Is(err, errdefs.KindFailedPrecondition) || len(errdefs.Hints(err)) != 1 || !strings.Contains(errdefs.Hints(err)[0], "colima start") {
		t.Fatalf("Require err = %v, hints %v", err, errdefs.Hints(err))
	}
}

func TestDetectPrefersReachableEngine(t *testing.T) {
	t.Parallel()
	f := execx.NewFake().Installed("docker", "podman").
		On(lineDockerContexts, execx.FakeResponse{Stdout: dockerContextsColima}).
		On(lineDockerInfo, execx.FakeResponse{Stdout: dockerInfoDown}).
		On(linePodmanInfo, execx.FakeResponse{Stdout: podmanInfoRunning}).
		On(linePodmanMachines, execx.FakeResponse{Stdout: podmanMachines})
	info, all, err := detector(f, nil).Detect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 || info.Engine != EnginePodman || !info.Reachable {
		t.Fatalf("info = %+v (all %d)", info, len(all))
	}
	if info.CPUs != 6 || info.CgroupVersion != "2" || !info.Rootless || info.Provider != ProviderPodmanMachine {
		t.Fatalf("podman info = %+v", info)
	}
	if info.ConfiguredMemoryBytes != 23999807488 || info.Context != "podman-machine-default" {
		t.Fatalf("machine config = %+v", info)
	}
}

func TestDetectRunningColima(t *testing.T) {
	t.Parallel()
	f := execx.NewFake().Installed("docker").
		On(lineDockerContexts, execx.FakeResponse{Stdout: dockerContextsColima}).
		On(lineDockerInfo, execx.FakeResponse{Stdout: dockerInfoRunning})
	info, err := detector(f, nil).Require(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if info.ServerVersion != "28.0.1" || info.CPUs != 10 || info.Arch != "arm64" || info.CgroupVersion != "2" || info.Rootless {
		t.Fatalf("info = %+v", info)
	}
	for _, c := range f.Calls() {
		if strings.HasPrefix(c, "colima") {
			t.Fatal("colima must not be queried when docker reports live resources")
		}
	}
}

func TestDetectHonorsForcedEngineAndDockerHost(t *testing.T) {
	t.Parallel()
	f := execx.NewFake().Installed("docker", "podman").
		On(lineDockerInfo, execx.FakeResponse{Stdout: dockerInfoRunning})
	env := map[string]string{"HANGAR_CONTAINER_ENGINE": "docker", "DOCKER_HOST": "unix:///Users/me/.orbstack/run/docker.sock"}
	info, all, err := detector(f, env).Detect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || info.Provider != ProviderOrbStack || info.Context != "DOCKER_HOST" {
		t.Fatalf("info = %+v", info)
	}
	for _, c := range f.Calls() {
		if strings.HasPrefix(c, "podman") || strings.Contains(c, "context ls") {
			t.Fatalf("unexpected call %q", c)
		}
	}
	if _, _, err := detector(f, map[string]string{"HANGAR_CONTAINER_ENGINE": "lxc"}).Detect(t.Context()); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("invalid engine err = %v", err)
	}
}

func TestDetectNothingInstalled(t *testing.T) {
	t.Parallel()
	_, _, err := detector(execx.NewFake(), nil).Detect(t.Context())
	if !errdefs.Is(err, errdefs.KindFailedPrecondition) || len(errdefs.Hints(err)) == 0 {
		t.Fatalf("err = %v", err)
	}
}

func TestDetectDockerCLIFailure(t *testing.T) {
	t.Parallel()
	f := execx.NewFake().Installed("docker").
		On(lineDockerContexts, execx.FakeResponse{Stderr: "context store corrupt", ExitCode: 1}).
		On(lineDockerInfo, execx.FakeResponse{Stdout: "not json"})
	info, _, err := detector(f, nil).Detect(t.Context())
	if err != nil || info.Reachable || info.Error == "" {
		t.Fatalf("info = %+v, err = %v", info, err)
	}
}

func TestClassifyDocker(t *testing.T) {
	t.Parallel()
	cases := []struct {
		ctx, endpoint, osName, goos string
		want                        Provider
	}{
		{"colima-work", "unix:///Users/me/.colima/work/docker.sock", "", "darwin", ProviderColima},
		{"desktop-linux", "unix:///Users/me/.docker/run/docker.sock", "Docker Desktop", "darwin", ProviderDockerDesktop},
		{"orbstack", "unix:///Users/me/.orbstack/run/docker.sock", "OrbStack", "darwin", ProviderOrbStack},
		{"rancher-desktop", "unix:///Users/me/.rd/docker.sock", "", "darwin", ProviderRancherDesktop},
		{"default", "unix:///var/run/docker.sock", "Ubuntu 24.04", "linux", ProviderNative},
		{"default", "tcp://10.0.0.5:2376", "", "darwin", ProviderUnknown},
	}
	for _, c := range cases {
		if got := classifyDocker(c.ctx, c.endpoint, c.osName, c.goos); got != c.want {
			t.Errorf("classifyDocker(%q, %q) = %s, want %s", c.ctx, c.endpoint, got, c.want)
		}
	}
	if got := (Info{Provider: ProviderColima, Endpoint: "unix:///Users/me/.colima/work/docker.sock"}).StartHint(); got != "colima start --profile work" {
		t.Errorf("profile hint = %q", got)
	}
}
