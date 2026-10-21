// Package container detects and inspects the local container engine (Docker via
// colima, Docker Desktop, OrbStack or Rancher Desktop, or Podman) that labs run on.
package container

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/execx"
)

// Engine is a container engine CLI.
type Engine string

// Supported engines.
const (
	EngineDocker Engine = "docker"
	EnginePodman Engine = "podman"
)

// Provider is what actually runs the engine.
type Provider string

// Known providers.
const (
	ProviderColima         Provider = "colima"
	ProviderDockerDesktop  Provider = "docker-desktop"
	ProviderOrbStack       Provider = "orbstack"
	ProviderRancherDesktop Provider = "rancher-desktop"
	ProviderPodmanMachine  Provider = "podman-machine"
	ProviderNative         Provider = "native"
	ProviderUnknown        Provider = "unknown"
)

// Info describes one container engine.
type Info struct {
	Engine        Engine   `json:"engine"`
	Provider      Provider `json:"provider"`
	Context       string   `json:"context,omitempty"`
	Endpoint      string   `json:"endpoint,omitempty"`
	ClientVersion string   `json:"clientVersion,omitempty"`
	ServerVersion string   `json:"serverVersion,omitempty"`
	Reachable     bool     `json:"reachable"`
	Error         string   `json:"error,omitempty"`
	OS            string   `json:"os,omitempty"`
	Arch          string   `json:"arch,omitempty"`
	KernelVersion string   `json:"kernelVersion,omitempty"`
	CgroupVersion string   `json:"cgroupVersion,omitempty"`
	Rootless      bool     `json:"rootless,omitempty"`
	CPUs          int      `json:"cpus,omitempty"`
	MemoryBytes   int64    `json:"memoryBytes,omitempty"`
	// Configured VM sizing, known even while a colima or podman VM is stopped.
	ConfiguredCPUs        int   `json:"configuredCpus,omitempty"`
	ConfiguredMemoryBytes int64 `json:"configuredMemoryBytes,omitempty"`
}

// EffectiveResources returns live resources, or the configured VM size when the
// engine is not running.
func (i Info) EffectiveResources() (cpus int, memory int64) {
	if i.Reachable && i.CPUs > 0 {
		return i.CPUs, i.MemoryBytes
	}
	return i.ConfiguredCPUs, i.ConfiguredMemoryBytes
}

// ColimaProfile returns the colima profile serving this engine, or "" when the
// engine is not provided by colima.
func (i Info) ColimaProfile() string {
	if i.Provider != ProviderColima {
		return ""
	}
	if p := colimaProfile(i.Endpoint); p != "" {
		return p
	}
	return "default"
}

// StartHint returns the command that starts this engine.
func (i Info) StartHint() string {
	switch i.Provider {
	case ProviderColima:
		if p := i.ColimaProfile(); p != "default" {
			return "colima start --profile " + p
		}
		return "colima start"
	case ProviderDockerDesktop:
		return "open -a Docker"
	case ProviderOrbStack:
		return "orb start"
	case ProviderRancherDesktop:
		return "open -a 'Rancher Desktop'"
	case ProviderPodmanMachine:
		return "podman machine start"
	case ProviderNative:
		if i.Engine == EnginePodman {
			return "systemctl --user start podman.socket"
		}
		return "sudo systemctl start docker"
	default:
		return "start your container engine"
	}
}

// Detector inspects container engines through their CLIs, the same way kind does.
type Detector struct {
	Run    execx.Runner
	Getenv func(string) string
	GOOS   string
	// Timeout bounds each CLI call (default 15s).
	Timeout time.Duration
}

// Detect probes docker and podman concurrently and returns the preferred
// engine plus every engine found. HANGAR_CONTAINER_ENGINE (docker|podman)
// forces a choice. The preferred engine may be unreachable; check Reachable.
func (d *Detector) Detect(ctx context.Context) (Info, []Info, error) {
	forced := Engine(strings.ToLower(strings.TrimSpace(d.getenv("HANGAR_CONTAINER_ENGINE"))))
	if forced != "" && forced != EngineDocker && forced != EnginePodman {
		return Info{}, nil, errdefs.Newf(errdefs.KindInvalidArgument,
			"HANGAR_CONTAINER_ENGINE=%q: must be docker or podman", forced)
	}

	engines := []Engine{EngineDocker, EnginePodman}
	results := make([]*Info, len(engines))
	var wg sync.WaitGroup
	for i, e := range engines {
		if forced != "" && e != forced {
			continue
		}
		if _, err := d.Run.LookPath(string(e)); err != nil {
			continue
		}
		wg.Go(func() {
			var info Info
			if e == EngineDocker {
				info = d.probeDocker(ctx)
			} else {
				info = d.probePodman(ctx)
			}
			results[i] = &info
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return Info{}, nil, err
	}

	var all []Info
	for _, r := range results {
		if r != nil {
			all = append(all, *r)
		}
	}
	if len(all) == 0 {
		msg := "no container engine found (docker or podman)"
		if forced != "" {
			msg = string(forced) + " not found in PATH"
		}
		return Info{}, nil, errdefs.WithHint(errdefs.New(errdefs.KindFailedPrecondition, msg),
			"install one: brew install colima docker && colima start (or Docker Desktop, OrbStack, Podman)")
	}
	for i := range all {
		if all[i].Reachable {
			return all[i], all, nil
		}
	}
	return all[0], all, nil
}

// Require returns the preferred engine, failing with an actionable error when it is not running.
func (d *Detector) Require(ctx context.Context) (Info, error) {
	info, _, err := d.Detect(ctx)
	if err != nil {
		return Info{}, err
	}
	if !info.Reachable {
		return info, errdefs.WithHint(
			errdefs.Newf(errdefs.KindFailedPrecondition, "%s (%s) is not running: %s", info.Engine, info.Provider, info.Error),
			"start it: "+info.StartHint())
	}
	return info, nil
}

func (d *Detector) getenv(k string) string {
	if d.Getenv == nil {
		return ""
	}
	return d.Getenv(k)
}

func (d *Detector) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	timeout := d.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := d.Run.Run(ctx, execx.Cmd{Name: name, Args: args})
	return res.Stdout, err
}

type dockerContext struct {
	Name           string `json:"Name"`
	DockerEndpoint string `json:"DockerEndpoint"`
	Current        bool   `json:"Current"`
}

type dockerInfo struct {
	ServerVersion   string   `json:"ServerVersion"`
	ServerErrors    []string `json:"ServerErrors"`
	NCPU            int      `json:"NCPU"`
	MemTotal        int64    `json:"MemTotal"`
	OSType          string   `json:"OSType"`
	Architecture    string   `json:"Architecture"`
	OperatingSystem string   `json:"OperatingSystem"`
	KernelVersion   string   `json:"KernelVersion"`
	CgroupVersion   string   `json:"CgroupVersion"`
	SecurityOptions []string `json:"SecurityOptions"`
	ClientInfo      struct {
		Version string `json:"Version"`
	} `json:"ClientInfo"`
}

func (d *Detector) probeDocker(ctx context.Context) Info {
	info := Info{Engine: EngineDocker, Provider: ProviderUnknown}
	if host := d.getenv("DOCKER_HOST"); host != "" {
		info.Context, info.Endpoint = "DOCKER_HOST", host
	} else if out, err := d.run(ctx, "docker", "context", "ls", "--format", "{{json .}}"); err == nil {
		for line := range strings.SplitSeq(string(out), "\n") {
			var c dockerContext
			if json.Unmarshal([]byte(line), &c) == nil && c.Current {
				info.Context, info.Endpoint = c.Name, c.DockerEndpoint
			}
		}
	}

	// `docker info` exits 0 even when the daemon is down; ServerErrors tells.
	out, err := d.run(ctx, "docker", "info", "--format", "{{json .}}")
	var di dockerInfo
	switch {
	case err != nil:
		info.Error = err.Error()
	case json.Unmarshal(out, &di) != nil:
		info.Error = "unexpected output from docker info"
	case len(di.ServerErrors) > 0:
		info.Error = di.ServerErrors[0]
	case di.ServerVersion == "":
		info.Error = "docker daemon did not report a version"
	default:
		info.Reachable = true
	}
	info.ClientVersion = di.ClientInfo.Version
	info.ServerVersion = di.ServerVersion
	info.OS, info.Arch, info.KernelVersion = di.OSType, normalizeArch(di.Architecture), di.KernelVersion
	info.CgroupVersion = di.CgroupVersion
	info.CPUs, info.MemoryBytes = di.NCPU, di.MemTotal
	for _, opt := range di.SecurityOptions {
		if strings.Contains(opt, "name=rootless") {
			info.Rootless = true
		}
	}
	info.Provider = classifyDocker(info.Context, info.Endpoint, di.OperatingSystem, d.GOOS)
	if info.Provider == ProviderColima && !info.Reachable {
		d.colimaConfig(ctx, &info)
	}
	return info
}

func classifyDocker(contextName, endpoint, operatingSystem, goos string) Provider {
	c, e, osName := strings.ToLower(contextName), strings.ToLower(endpoint), strings.ToLower(operatingSystem)
	switch {
	case strings.HasPrefix(c, "colima") || strings.Contains(e, "/.colima/"):
		return ProviderColima
	case c == "desktop-linux" || strings.Contains(osName, "docker desktop") || strings.Contains(e, "/.docker/run/docker.sock"):
		return ProviderDockerDesktop
	case c == "orbstack" || strings.Contains(e, "/.orbstack/") || strings.Contains(osName, "orbstack"):
		return ProviderOrbStack
	case c == "rancher-desktop" || strings.Contains(e, "/.rd/"):
		return ProviderRancherDesktop
	case goos == "linux" && (e == "" || strings.HasPrefix(e, "unix:///var/run/docker.sock") || strings.HasPrefix(e, "unix:///run/")):
		return ProviderNative
	default:
		return ProviderUnknown
	}
}

// colimaProfile extracts the profile from an endpoint like unix:///Users/me/.colima/work/docker.sock.
func colimaProfile(endpoint string) string {
	_, rest, ok := strings.Cut(endpoint, "/.colima/")
	if !ok {
		return ""
	}
	profile, _, _ := strings.Cut(rest, "/")
	return profile
}

func (d *Detector) colimaConfig(ctx context.Context, info *Info) {
	if _, err := d.Run.LookPath("colima"); err != nil {
		return
	}
	out, err := d.run(ctx, "colima", "list", "--json")
	if err != nil {
		return
	}
	want := colimaProfile(info.Endpoint)
	if want == "" {
		want = "default"
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		var p struct {
			Name   string `json:"name"`
			Arch   string `json:"arch"`
			CPUs   int    `json:"cpus"`
			Memory int64  `json:"memory"`
		}
		if json.Unmarshal([]byte(line), &p) == nil && p.Name == want {
			info.ConfiguredCPUs, info.ConfiguredMemoryBytes = p.CPUs, p.Memory
			if info.Arch == "" {
				info.Arch = normalizeArch(p.Arch)
			}
		}
	}
}

type podmanInfo struct {
	Host struct {
		Arch          string `json:"arch"`
		OS            string `json:"os"`
		Kernel        string `json:"kernel"`
		CPUs          int    `json:"cpus"`
		MemTotal      int64  `json:"memTotal"`
		CgroupVersion string `json:"cgroupVersion"`
		Security      struct {
			Rootless bool `json:"rootless"`
		} `json:"security"`
	} `json:"host"`
	Version struct {
		Version string `json:"Version"`
	} `json:"version"`
}

func (d *Detector) probePodman(ctx context.Context) Info {
	info := Info{Engine: EnginePodman, Provider: ProviderNative}
	if d.GOOS == "darwin" || d.GOOS == "windows" {
		info.Provider = ProviderPodmanMachine
	}
	out, err := d.run(ctx, "podman", "info", "--format", "json")
	var pi podmanInfo
	switch {
	case err != nil:
		info.Error = err.Error()
	case json.Unmarshal(out, &pi) != nil:
		info.Error = "unexpected output from podman info"
	default:
		info.Reachable = true
		info.ServerVersion = pi.Version.Version
		info.OS, info.Arch, info.KernelVersion = pi.Host.OS, normalizeArch(pi.Host.Arch), pi.Host.Kernel
		info.CPUs, info.MemoryBytes = pi.Host.CPUs, pi.Host.MemTotal
		info.CgroupVersion = strings.TrimPrefix(pi.Host.CgroupVersion, "v")
		info.Rootless = pi.Host.Security.Rootless
	}
	if info.Provider == ProviderPodmanMachine {
		d.podmanMachineConfig(ctx, &info)
	}
	return info
}

func (d *Detector) podmanMachineConfig(ctx context.Context, info *Info) {
	out, err := d.run(ctx, "podman", "machine", "list", "--format", "json")
	if err != nil {
		return
	}
	var machines []struct {
		Name    string `json:"Name"`
		Default bool   `json:"Default"`
		Running bool   `json:"Running"`
		CPUs    int    `json:"CPUs"`
		Memory  string `json:"Memory"`
	}
	if json.Unmarshal(out, &machines) != nil || len(machines) == 0 {
		return
	}
	m := machines[0]
	for _, c := range machines {
		if c.Default || c.Running {
			m = c
			break
		}
	}
	info.Context = m.Name
	info.ConfiguredCPUs = m.CPUs
	if mem, err := parseInt64(m.Memory); err == nil {
		info.ConfiguredMemoryBytes = mem
	}
}

func parseInt64(s string) (int64, error) { return strconv.ParseInt(strings.TrimSpace(s), 10, 64) }

func normalizeArch(a string) string {
	switch strings.ToLower(a) {
	case "x86_64", "amd64":
		return "amd64"
	case "aarch64", "arm64":
		return "arm64"
	default:
		return strings.ToLower(a)
	}
}
