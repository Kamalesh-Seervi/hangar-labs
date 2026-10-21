package doctor

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/config"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/container"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/execx"
)

const (
	contextsColima = `{"Name":"colima","DockerEndpoint":"unix:///Users/me/.colima/default/docker.sock","Current":true}`
	infoDown       = `{"ServerVersion":"","ServerErrors":["Cannot connect to the Docker daemon. Is the docker daemon running?"],"ClientInfo":{"Version":"28.0.4"}}`
	colimaList     = `{"name":"default","status":"Stopped","arch":"aarch64","cpus":10,"memory":30064771072}`
)

func infoRunning(cpus int, memGiB int64, cgroup string) string {
	return `{"ServerVersion":"28.0.1","NCPU":` + strconv.Itoa(cpus) + `,"MemTotal":` + strconv.FormatInt(memGiB*gib, 10) +
		`,"OSType":"linux","Architecture":"aarch64","CgroupVersion":"` + cgroup + `","ClientInfo":{"Version":"28.0.4"}}`
}

type fakeResolver struct {
	addrs []string
	err   error
}

func (r fakeResolver) LookupHost(context.Context, string) ([]string, error) { return r.addrs, r.err }

type nopListener struct{}

func (nopListener) Accept() (net.Conn, error) { return nil, errors.New("not implemented") }
func (nopListener) Close() error              { return nil }
func (nopListener) Addr() net.Addr            { return &net.TCPAddr{} }

func listenWith(errs map[string]error) func(context.Context, string, string) (net.Listener, error) {
	return func(_ context.Context, _, addr string) (net.Listener, error) {
		if err, ok := errs[addr]; ok {
			return nil, &net.OpError{Op: "listen", Net: "tcp", Err: os.NewSyscallError("bind", err)}
		}
		return nopListener{}, nil
	}
}

type setup struct {
	fake      *execx.Fake
	dockerOut string
	resolver  Resolver
	listenErr map[string]error
	store     func(context.Context) (int, error)
	free      uint64
}

func newDoctor(t *testing.T, s setup) *Doctor {
	t.Helper()
	f := s.fake
	if f == nil {
		f = execx.NewFake().Installed("docker", "colima", "terraform", "kubectl").
			On(execx.Line("docker", "context", "ls", "--format", "{{json .}}"), execx.FakeResponse{Stdout: contextsColima}).
			On(execx.Line("docker", "info", "--format", "{{json .}}"), execx.FakeResponse{Stdout: s.dockerOut}).
			On(execx.Line("colima", "list", "--json"), execx.FakeResponse{Stdout: colimaList})
	}
	if s.resolver == nil {
		s.resolver = fakeResolver{addrs: []string{"::1", "127.0.0.1"}}
	}
	if s.store == nil {
		s.store = func(context.Context) (int, error) { return 1, nil }
	}
	if s.free == 0 {
		s.free = 200 * gib
	}
	root := t.TempDir()
	return &Doctor{
		Detector:   &container.Detector{Run: f, GOOS: "darwin", Getenv: func(string) string { return "" }},
		Exec:       f,
		Paths:      config.Paths{ConfigDir: root, StateDir: filepath.Join(root, "state"), CacheDir: filepath.Join(root, "cache")},
		UIAddress:  config.DefaultUIAddress,
		StoreCheck: s.store,
		Resolver:   s.resolver,
		Listen:     listenWith(s.listenErr),
		FreeBytes:  func(string) (uint64, error) { return s.free, nil },
	}
}

func byID(t *testing.T, rep Report, id string) Result {
	t.Helper()
	for _, r := range rep.Results {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("no result %q in %+v", id, rep.Results)
	return Result{}
}

func TestHealthyHost(t *testing.T) {
	t.Parallel()
	rep := newDoctor(t, setup{dockerOut: infoRunning(10, 28, "2")}).Run(t.Context())
	if err := rep.Err(); err != nil {
		t.Fatalf("unexpected failure: %v\n%+v", err, rep.Results)
	}
	if rep.Count(StatusWarn) != 0 {
		t.Fatalf("unexpected warnings: %+v", rep.Results)
	}
	if r := byID(t, rep, "engine"); r.Status != StatusOK || !strings.Contains(r.Message, "docker 28.0.1 via colima") {
		t.Fatalf("engine = %+v", r)
	}
	if r := byID(t, rep, "tool-iac"); r.Status != StatusOK || !strings.Contains(r.Message, "terraform") {
		t.Fatalf("terraform should satisfy the IaC tool check: %+v", r)
	}
	if r := byID(t, rep, "tool-ollama"); r.Status != StatusInfo || r.Hint == "" {
		t.Fatalf("missing optional tool = %+v", r)
	}
	if rep.Engine == nil || rep.Engine.Provider != container.ProviderColima {
		t.Fatalf("report engine = %+v", rep.Engine)
	}
}

func TestStoppedEngineFailsWithStartHint(t *testing.T) {
	t.Parallel()
	rep := newDoctor(t, setup{dockerOut: infoDown}).Run(t.Context())
	if !errdefs.Is(rep.Err(), errdefs.KindFailedPrecondition) {
		t.Fatalf("Err = %v", rep.Err())
	}
	if r := byID(t, rep, "engine"); r.Status != StatusFail || r.Hint != "colima start" {
		t.Fatalf("engine = %+v", r)
	}
	if r := byID(t, rep, "resources"); r.Status != StatusOK || !strings.Contains(r.Message, "configured; engine stopped") {
		t.Fatalf("resources = %+v", r)
	}
	if r := byID(t, rep, "cgroup"); r.Status != StatusInfo {
		t.Fatalf("cgroup = %+v", r)
	}
}

func TestResourceThresholds(t *testing.T) {
	t.Parallel()
	small := newDoctor(t, setup{dockerOut: infoRunning(4, 8, "2")}).Run(t.Context())
	r := byID(t, small, "resources")
	if r.Status != StatusWarn || r.Hint != "colima stop && colima start --cpu 6 --memory 12" {
		t.Fatalf("small = %+v", r)
	}
	tiny := newDoctor(t, setup{dockerOut: infoRunning(1, 2, "2")}).Run(t.Context())
	if r := byID(t, tiny, "resources"); r.Status != StatusFail {
		t.Fatalf("tiny = %+v", r)
	}
	// VMs report slightly less memory than configured; 12 GiB configured must not warn.
	almost := newDoctor(t, setup{dockerOut: `{"ServerVersion":"28.0.1","NCPU":6,"MemTotal":12500000000,"CgroupVersion":"2"}`}).Run(t.Context())
	if r := byID(t, almost, "resources"); r.Status != StatusOK {
		t.Fatalf("almost = %+v", r)
	}
}

func TestCgroupV1Fails(t *testing.T) {
	t.Parallel()
	rep := newDoctor(t, setup{dockerOut: infoRunning(8, 16, "1")}).Run(t.Context())
	if r := byID(t, rep, "cgroup"); r.Status != StatusFail || r.Hint == "" {
		t.Fatalf("cgroup = %+v", r)
	}
}

func TestPortsAndDNS(t *testing.T) {
	t.Parallel()
	rep := newDoctor(t, setup{
		dockerOut: infoRunning(8, 16, "2"),
		listenErr: map[string]error{"127.0.0.1:80": syscall.EADDRINUSE, "127.0.0.1:443": syscall.EACCES},
		resolver:  fakeResolver{addrs: []string{"10.1.2.3"}},
	}).Run(t.Context())
	if r := byID(t, rep, "port-http"); r.Status != StatusWarn || r.Hint == "" {
		t.Fatalf("port-http = %+v", r)
	}
	if r := byID(t, rep, "port-https"); r.Status != StatusInfo {
		t.Fatalf("port-https = %+v", r)
	}
	if r := byID(t, rep, "port-ui"); r.Status != StatusOK {
		t.Fatalf("port-ui = %+v", r)
	}
	if r := byID(t, rep, "dns"); r.Status != StatusWarn {
		t.Fatalf("dns = %+v", r)
	}
	if rep.Err() != nil {
		t.Fatal("warnings alone must not fail doctor")
	}
}

func TestStoreAndDisk(t *testing.T) {
	t.Parallel()
	storeErr := errdefs.WithHint(errdefs.New(errdefs.KindFailedPrecondition, "schema v9 is newer"), "brew upgrade hangar")
	rep := newDoctor(t, setup{
		dockerOut: infoRunning(8, 16, "2"),
		store:     func(context.Context) (int, error) { return 0, storeErr },
		free:      2 * gib,
	}).Run(t.Context())
	if r := byID(t, rep, "state"); r.Status != StatusFail || r.Hint != "brew upgrade hangar" {
		t.Fatalf("state = %+v", r)
	}
	ok := newDoctor(t, setup{dockerOut: infoRunning(8, 16, "2"), free: 2 * gib}).Run(t.Context())
	if r := byID(t, ok, "disk"); r.Status != StatusWarn {
		t.Fatalf("disk = %+v", r)
	}
}

func TestNoEngineInstalled(t *testing.T) {
	t.Parallel()
	rep := newDoctor(t, setup{fake: execx.NewFake()}).Run(t.Context())
	if r := byID(t, rep, "engine"); r.Status != StatusFail || r.Hint == "" {
		t.Fatalf("engine = %+v", r)
	}
	if r := byID(t, rep, "resources"); r.Status != StatusInfo {
		t.Fatalf("resources = %+v", r)
	}
}

func TestResizeHints(t *testing.T) {
	t.Parallel()
	cases := map[container.Provider]string{
		container.ProviderPodmanMachine: "podman machine stop && podman machine set --cpus 6 --memory 12288 && podman machine start",
		container.ProviderDockerDesktop: "Docker Desktop → Settings → Resources: at least 6 CPUs and 12 GiB memory",
	}
	for p, want := range cases {
		if got := ResizeHint(container.Info{Provider: p}, 6, 12); got != want {
			t.Errorf("%s: %q", p, got)
		}
	}
	work := container.Info{Provider: container.ProviderColima, Endpoint: "unix:///Users/me/.colima/work/docker.sock"}
	if got := ResizeHint(work, 6, 12); got != "colima stop --profile work && colima start --profile work --cpu 6 --memory 12" {
		t.Errorf("colima profile hint = %q", got)
	}
}

func TestProxyCheck(t *testing.T) {
	t.Parallel()
	d := newDoctor(t, setup{dockerOut: infoRunning(8, 16, "2")})

	d.Getenv = func(string) string { return "" }
	if _, ok := d.checkProxy(t.Context()); ok {
		t.Fatal("no proxy configured: no result expected")
	}

	env := map[string]string{"HTTPS_PROXY": "http://user:s3cret@proxy.corp.example:83"}
	d.Getenv = func(k string) string { return env[k] }
	var dialed string
	d.Dial = func(_ context.Context, _, addr string) (net.Conn, error) {
		dialed = addr
		return nil, &net.OpError{Op: "dial", Err: &net.DNSError{Err: "no such host", Name: "proxy.corp.example", IsNotFound: true}}
	}
	r, ok := d.checkProxy(t.Context())
	if !ok || r.Status != StatusWarn || dialed != "proxy.corp.example:83" || !strings.Contains(r.Message, "host not found") || r.Hint == "" {
		t.Fatalf("unreachable proxy = %+v (dialed %q)", r, dialed)
	}
	if strings.Contains(r.Message, "s3cret") {
		t.Fatalf("proxy credentials leaked: %q", r.Message)
	}

	env = map[string]string{"http_proxy": "proxy.corp.example"} // scheme-less, no port
	d.Dial = func(_ context.Context, _, addr string) (net.Conn, error) {
		dialed = addr
		c1, c2 := net.Pipe()
		_ = c2.Close()
		return c1, nil
	}
	d.EgressDial = func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("blocked") }
	r, ok = d.checkProxy(t.Context())
	if !ok || r.Status != StatusOK || dialed != "proxy.corp.example:80" || !strings.Contains(r.Message, "caches use it") {
		t.Fatalf("reachable proxy = %+v (dialed %q)", r, dialed)
	}
	d.EgressDial = func(context.Context, string, string) (net.Conn, error) {
		c1, c2 := net.Pipe()
		_ = c2.Close()
		return c1, nil
	}
	if r, _ := d.checkProxy(t.Context()); !strings.Contains(r.Message, "go direct") || r.Hint == "" {
		t.Fatalf("direct egress = %+v", r)
	}
}
