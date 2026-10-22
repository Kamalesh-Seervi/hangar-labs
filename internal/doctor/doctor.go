// Package doctor checks that the host can run hangar labs and explains how to
// fix what is missing.
package doctor

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/container"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/execx"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/fsutil"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/registry"
)

// Status is the outcome of one check.
type Status string

// Check outcomes, from best to worst. Info marks optional, purely informational results.
const (
	StatusOK   Status = "ok"
	StatusInfo Status = "info"
	StatusWarn Status = "warn"
	StatusFail Status = "fail"
)

// Result is one check outcome.
type Result struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Status  Status `json:"status"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

// Report collects all results.
type Report struct {
	Engine  *container.Info  `json:"engine,omitempty"`
	Engines []container.Info `json:"engines,omitempty"`
	Results []Result         `json:"results"`
}

// Count returns how many results have status s.
func (r Report) Count(s Status) int {
	n := 0
	for _, res := range r.Results {
		if res.Status == s {
			n++
		}
	}
	return n
}

// Err returns a KindFailedPrecondition error when any check failed.
func (r Report) Err() error {
	if n := r.Count(StatusFail); n > 0 {
		return errdefs.Newf(errdefs.KindFailedPrecondition, "%d check(s) failed", n)
	}
	return nil
}

// Resource guidance for a lab with the gitops and observability profiles.
const (
	MinCPUs              = 2
	MinMemoryGiB         = 4
	RecommendedCPUs      = 6
	RecommendedMemoryGiB = 12
	minFreeDiskGiB       = 10
	gib                  = 1 << 30
)

// Resolver is the subset of net.Resolver used by the DNS check.
type Resolver interface {
	LookupHost(ctx context.Context, host string) ([]string, error)
}

// Doctor runs host checks. Zero-value function fields fall back to real implementations.
type Doctor struct {
	Detector  *container.Detector
	Exec      execx.Runner
	Paths     config.Paths
	UIAddress string
	// LabDomain is the wildcard domain labs use (default hangar.localhost).
	LabDomain string
	// StoreCheck opens the state database and returns its schema version.
	StoreCheck func(ctx context.Context) (int, error)
	Resolver   Resolver
	Listen     func(ctx context.Context, network, address string) (net.Listener, error)
	Dial       func(ctx context.Context, network, address string) (net.Conn, error)
	// EgressDial probes direct TLS access to Docker Hub (nil = real network).
	EgressDial func(ctx context.Context, network, address string) (net.Conn, error)
	FreeBytes  func(path string) (uint64, error)
	Getenv     func(string) string
}

// Run executes every check. It never fails as a whole; problems are results.
func (d *Doctor) Run(ctx context.Context) Report {
	var rep Report
	engine := d.checkEngine(ctx, &rep)
	rep.Results = append(rep.Results, d.checkResources(engine), d.checkCgroup(engine))
	if r, ok := d.checkRootless(engine); ok {
		rep.Results = append(rep.Results, r)
	}
	rep.Results = append(rep.Results, d.checkPorts(ctx)...)
	rep.Results = append(rep.Results, d.checkDNS(ctx))
	if r, ok := d.checkProxy(ctx); ok {
		rep.Results = append(rep.Results, r)
	}
	rep.Results = append(rep.Results, d.checkState(ctx)...)
	rep.Results = append(rep.Results, d.checkTools()...)
	return rep
}

func (d *Doctor) checkEngine(ctx context.Context, rep *Report) *container.Info {
	res := Result{ID: "engine", Title: "Container engine"}
	info, all, err := d.Detector.Detect(ctx)
	rep.Engines = all
	switch {
	case err != nil:
		res.Status, res.Message = StatusFail, err.Error()
		res.Hint = strings.Join(errdefs.Hints(err), "; ")
		rep.Results = append(rep.Results, res)
		return nil
	case !info.Reachable:
		res.Status = StatusFail
		res.Message = fmt.Sprintf("%s (%s) is not running: %s", info.Engine, info.Provider, info.Error)
		res.Hint = info.StartHint()
	default:
		res.Status = StatusOK
		res.Message = fmt.Sprintf("%s %s via %s", info.Engine, info.ServerVersion, info.Provider)
		if info.Context != "" {
			res.Message += " (context " + info.Context + ")"
		}
	}
	rep.Engine = &info
	rep.Results = append(rep.Results, res)
	return &info
}

func (d *Doctor) checkResources(info *container.Info) Result {
	res := Result{ID: "resources", Title: "Engine resources"}
	if info == nil {
		res.Status, res.Message = StatusInfo, "skipped: no container engine"
		return res
	}
	cpus, mem := info.EffectiveResources()
	if cpus == 0 || mem == 0 {
		res.Status, res.Message = StatusWarn, "could not determine CPUs and memory available to containers"
		return res
	}
	res.Message = fmt.Sprintf("%d CPUs, %.1f GiB memory", cpus, float64(mem)/gib)
	if !info.Reachable {
		res.Message += " (configured; engine stopped)"
	}
	switch {
	case cpus < MinCPUs || mem < MinMemoryGiB*gib:
		res.Status = StatusFail
		res.Message += fmt.Sprintf("; at least %d CPUs and %d GiB are required", MinCPUs, MinMemoryGiB)
		res.Hint = ResizeHint(*info, RecommendedCPUs, RecommendedMemoryGiB)
	case cpus < RecommendedCPUs || mem < RecommendedMemoryGiB*gib*95/100: // VMs report slightly less than configured
		res.Status = StatusWarn
		res.Message += fmt.Sprintf("; %d CPUs and %d GiB are recommended for the gitops + observability profiles",
			RecommendedCPUs, RecommendedMemoryGiB)
		res.Hint = ResizeHint(*info, RecommendedCPUs, RecommendedMemoryGiB)
	default:
		res.Status = StatusOK
	}
	return res
}

// ResizeHint explains how to give the engine more CPUs and memory.
func ResizeHint(info container.Info, cpus, memGiB int) string {
	switch info.Provider {
	case container.ProviderColima:
		profile := ""
		if p := info.ColimaProfile(); p != "default" {
			profile = " --profile " + p
		}
		return fmt.Sprintf("colima stop%s && colima start%s --cpu %d --memory %d", profile, profile, cpus, memGiB)
	case container.ProviderPodmanMachine:
		return fmt.Sprintf("podman machine stop && podman machine set --cpus %d --memory %d && podman machine start", cpus, memGiB*1024)
	case container.ProviderDockerDesktop:
		return fmt.Sprintf("Docker Desktop → Settings → Resources: at least %d CPUs and %d GiB memory", cpus, memGiB)
	case container.ProviderOrbStack:
		return fmt.Sprintf("OrbStack → Settings → System: raise the memory limit to at least %d GiB", memGiB)
	case container.ProviderRancherDesktop:
		return fmt.Sprintf("Rancher Desktop → Preferences → Virtual Machine: at least %d CPUs and %d GiB", cpus, memGiB)
	default:
		return fmt.Sprintf("give the container engine at least %d CPUs and %d GiB of memory", cpus, memGiB)
	}
}

func (d *Doctor) checkCgroup(info *container.Info) Result {
	res := Result{ID: "cgroup", Title: "cgroup version"}
	switch {
	case info == nil || !info.Reachable || info.CgroupVersion == "":
		res.Status, res.Message = StatusInfo, "skipped: engine not running"
	case info.CgroupVersion == "1":
		res.Status = StatusFail
		res.Message = "cgroup v1: recent Kubernetes releases refuse to run on cgroup v1 hosts"
		res.Hint = "use a cgroup v2 host (Ubuntu 22.04+, RHEL 9+, Debian 11+) or a VM-based engine such as colima"
	default:
		res.Status, res.Message = StatusOK, "cgroup v"+info.CgroupVersion
	}
	return res
}

func (d *Doctor) checkRootless(info *container.Info) (Result, bool) {
	if info == nil || !info.Reachable || !info.Rootless {
		return Result{}, false
	}
	res := Result{
		ID: "rootless", Title: "Rootless mode", Status: StatusWarn,
		Message: fmt.Sprintf("%s runs rootless; kind needs cgroup delegation and cannot publish ports below 1024", info.Engine),
	}
	if info.Provider == container.ProviderPodmanMachine {
		res.Hint = "podman machine stop && podman machine set --rootful && podman machine start"
	} else {
		res.Hint = "see https://kind.sigs.k8s.io/docs/user/rootless/"
	}
	return res, true
}

func (d *Doctor) checkPorts(ctx context.Context) []Result {
	listen := d.Listen
	if listen == nil {
		listen = func(ctx context.Context, network, address string) (net.Listener, error) {
			var lc net.ListenConfig
			return lc.Listen(ctx, network, address)
		}
	}
	probe := func(id, title, addr, busyMsg string) Result {
		res := Result{ID: id, Title: title}
		l, err := listen(ctx, "tcp", addr)
		switch {
		case err == nil:
			_ = l.Close()
			res.Status, res.Message = StatusOK, addr+" is free"
		case errors.Is(err, syscall.EADDRINUSE):
			res.Status, res.Message = StatusWarn, addr+" is in use"
			res.Hint = busyMsg
		case errors.Is(err, syscall.EACCES):
			res.Status, res.Message = StatusInfo, addr+": no permission to probe (needs privileges); the container engine publishes it instead"
		default:
			res.Status, res.Message = StatusWarn, fmt.Sprintf("%s: %v", addr, err)
		}
		return res
	}
	results := []Result{
		probe("port-http", "Port 80", "127.0.0.1:80", "expected if a hangar lab is running; otherwise hangar maps the lab gateway to a free port such as 8080"),
		probe("port-https", "Port 443", "127.0.0.1:443", "expected if a hangar lab is running; otherwise hangar maps the lab gateway to a free port such as 8443"),
	}
	if d.UIAddress != "" {
		results = append(results, probe("port-ui", "Dashboard port", d.UIAddress,
			"is `hangar ui` or the hangar daemon already running? Otherwise set ui.address in the config"))
	}
	return results
}

func (d *Doctor) checkDNS(ctx context.Context) Result {
	domain := d.LabDomain
	if domain == "" {
		domain = "hangar.localhost"
	}
	host := "doctor-probe." + domain
	res := Result{ID: "dns", Title: "Lab DNS"}
	r := d.Resolver
	if r == nil {
		r = net.DefaultResolver
	}
	addrs, err := r.LookupHost(ctx, host)
	if err == nil && len(addrs) > 0 && !slices.ContainsFunc(addrs, func(a string) bool {
		ip := net.ParseIP(a)
		return ip == nil || !ip.IsLoopback()
	}) {
		res.Status, res.Message = StatusOK, "*."+domain+" resolves to loopback"
		return res
	}
	res.Status = StatusWarn
	res.Message = "*." + domain + " does not resolve to loopback for command-line tools (browsers still work)"
	res.Hint = "hangar connects to lab endpoints directly; for other tools enable systemd-resolved or use the *.127-0-0-1.sslip.io URLs"
	return res
}

// checkProxy verifies that configured HTTP(S) proxies are reachable. kind
// copies proxy settings into cluster nodes, so a dead proxy (for example a
// corporate proxy while off VPN) makes every image pull in the lab fail.
func (d *Doctor) checkProxy(ctx context.Context) (Result, bool) {
	getenv := d.Getenv
	if getenv == nil {
		return Result{}, false
	}
	var proxyURL string
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		if v := strings.TrimSpace(getenv(k)); v != "" {
			proxyURL = v
			break
		}
	}
	if proxyURL == "" {
		return Result{}, false
	}
	res := Result{ID: "proxy", Title: "HTTP proxy"}
	u, err := url.Parse(proxyURL)
	if err != nil || u.Host == "" {
		if u2, err2 := url.Parse("http://" + proxyURL); err2 == nil && u2.Host != "" {
			u, err = u2, nil
		}
	}
	if err != nil || u == nil || u.Host == "" {
		res.Status, res.Message = StatusWarn, "cannot parse proxy setting "+redactURL(proxyURL)
		return res, true
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), "80")
	}
	dial := d.Dial
	if dial == nil {
		dialer := &net.Dialer{Timeout: 3 * time.Second}
		dial = dialer.DialContext
	}
	dctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := dial(dctx, "tcp", host)
	if err != nil {
		res.Status = StatusWarn
		res.Message = fmt.Sprintf("proxy %s is unreachable (%v); kind passes proxy settings to cluster nodes, so image pulls in labs will fail", u.Host, shortErr(err))
		res.Hint = "connect to the network that provides the proxy, or unset HTTP_PROXY/HTTPS_PROXY before running hangar"
		return res, true
	}
	_ = conn.Close()
	mode, reason := registry.DetectEgress(ctx, getenv, d.EgressDial)
	res.Status = StatusOK
	if mode == registry.EgressDirect {
		res.Message = "proxy " + u.Host + " is reachable, and " + reason + ": image caches go direct (faster)"
		res.Hint = "set " + registry.EgressEnv + "=proxy if your network requires the proxy"
	} else {
		res.Message = "proxy " + u.Host + " is reachable; image caches use it (" + reason + ")"
	}
	return res, true
}

func redactURL(s string) string {
	if u, err := url.Parse(s); err == nil && u.User != nil {
		u.User = url.User("***")
		return u.String()
	}
	return s
}

func shortErr(err error) string {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		return "host not found"
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Err != nil {
		return opErr.Err.Error()
	}
	return err.Error()
}

func (d *Doctor) checkState(ctx context.Context) []Result {
	res := Result{ID: "state", Title: "State directory"}
	if err := d.Paths.Ensure(); err != nil {
		res.Status, res.Message = StatusFail, err.Error()
		res.Hint = "check permissions, or point HANGAR_HOME at a writable directory"
		return []Result{res}
	}
	if d.StoreCheck != nil {
		v, err := d.StoreCheck(ctx)
		if err != nil {
			res.Status, res.Message = StatusFail, err.Error()
			res.Hint = strings.Join(errdefs.Hints(err), "; ")
			return []Result{res}
		}
		res.Message = fmt.Sprintf("%s (schema v%d)", d.Paths.StateDir, v)
	} else {
		res.Message = d.Paths.StateDir
	}
	res.Status = StatusOK

	free := d.FreeBytes
	if free == nil {
		free = fsutil.FreeBytes
	}
	disk := Result{ID: "disk", Title: "Free disk space"}
	if b, err := free(d.Paths.StateDir); err != nil {
		disk.Status, disk.Message = StatusInfo, "could not determine: "+err.Error()
	} else {
		disk.Message = fmt.Sprintf("%.1f GiB available", float64(b)/gib)
		disk.Status = StatusOK
		if b < minFreeDiskGiB*gib {
			disk.Status = StatusWarn
			disk.Hint = fmt.Sprintf("labs pull many images; keep at least %d GiB free", minFreeDiskGiB)
		}
	}
	return []Result{res, disk}
}

type optionalTool struct {
	id, title string
	binaries  []string
	feature   string
	install   string
}

var optionalTools = []optionalTool{
	{"tool-kubectl", "kubectl", []string{"kubectl"}, "using kubectl against labs (hangar itself does not need it)", "brew install kubectl"},
	{"tool-iac", "OpenTofu / Terraform", []string{"tofu", "terraform"}, "the iac profile and IaC drift detection", "brew install opentofu"},
	{"tool-crc", "OpenShift Local", []string{"crc"}, "the crc provider for real OpenShift", "download from https://developers.redhat.com/products/openshift-local/overview"},
	{"tool-oc", "OpenShift CLI", []string{"oc"}, "oc workflows against OpenShift labs", "brew install openshift-cli"},
	{"tool-gcloud", "Google Cloud CLI", []string{"gcloud"}, "hangar cloudrun promote", "see https://cloud.google.com/sdk/docs/install"},
	{"tool-ollama", "Ollama", []string{"ollama"}, "private, local AI models", "brew install ollama"},
	{"tool-copilot", "GitHub Copilot CLI", []string{"copilot"}, "the native GitHub Copilot AI provider", "npm install -g @github/copilot"},
}

func (d *Doctor) checkTools() []Result {
	results := make([]Result, 0, len(optionalTools))
	for _, t := range optionalTools {
		res := Result{ID: t.id, Title: t.title}
		var found []string
		for _, b := range t.binaries {
			if p, err := d.Exec.LookPath(b); err == nil {
				found = append(found, p)
			}
		}
		if len(found) > 0 {
			res.Status, res.Message = StatusOK, strings.Join(found, ", ")
		} else {
			res.Status, res.Message = StatusInfo, "not installed (optional: "+t.feature+")"
			res.Hint = t.install
		}
		results = append(results, res)
	}
	return results
}
