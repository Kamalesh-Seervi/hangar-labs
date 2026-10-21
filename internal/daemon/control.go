package daemon

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/config"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/execx"
)

// Control manages the background service and reports on the server. The
// CLI and the dashboard share it.
type Control struct {
	Paths  config.Paths
	Run    execx.Runner
	Getenv func(string) string
	// ConfigFile is passed to the service when set (an explicit --config).
	ConfigFile string
}

// Service returns this OS's service manager.
func (c Control) Service() (Service, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	getenv := c.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	return NewService(ServiceOptions{GOOS: runtime.GOOS, Home: home, ConfigHome: getenv("XDG_CONFIG_HOME"), UID: os.Getuid(), Run: c.Run})
}

// Report is the service and server status, without the server token.
type Report struct {
	Service ServiceStatus `json:"service"`
	Server  *ServerReport `json:"server,omitempty"`
	// Logs says where the service logs go.
	Logs string `json:"logs"`
}

// ServerReport describes the running server.
type ServerReport struct {
	URL       string    `json:"url"`
	PID       int       `json:"pid"`
	Mode      string    `json:"mode"`
	Version   string    `json:"version"`
	StartedAt time.Time `json:"startedAt"`
}

// Status reports the service and the running server.
func (c Control) Status(ctx context.Context) (Report, error) {
	svc, err := c.Service()
	if err != nil {
		return Report{}, err
	}
	ss, err := svc.Status(ctx)
	if err != nil {
		return Report{}, err
	}
	r := Report{Service: ss, Logs: c.LogsLocation(svc)}
	if info, ok := Running(ctx, c.Paths); ok {
		r.Server = &ServerReport{URL: info.URL(), PID: info.PID, Mode: info.Mode, Version: info.Version, StartedAt: info.StartedAt}
	}
	return r, nil
}

// LogsLocation says where the service logs go.
func (c Control) LogsLocation(svc Service) string {
	if svc.Manager() == "systemd" {
		return "journalctl --user -u " + SystemdUnit
	}
	return LogFile(c.Paths)
}

// InstallOptions tune Install.
type InstallOptions struct {
	// Addr is the loopback address to listen on (default: config ui.address).
	Addr  string
	Pprof bool
	// Executable runs the service (default: this binary, via Executable).
	Executable string
}

// Install writes the service unit and (re)starts it.
func (c Control) Install(ctx context.Context, o InstallOptions) error {
	svc, err := c.Service()
	if err != nil {
		return err
	}
	if o.Addr != "" {
		if err := config.ValidateLoopbackAddress(o.Addr); err != nil {
			return errdefs.WithHint(errdefs.Wrap(errdefs.KindInvalidArgument, err), "use a loopback host:port, for example 127.0.0.1:4264")
		}
	}
	exe := o.Executable
	if exe == "" {
		if exe, err = Executable(exec.LookPath); err != nil {
			return err
		}
	}
	args := []string{"daemon", "run"}
	if o.Addr != "" {
		args = append(args, "--addr", o.Addr)
	}
	if o.Pprof {
		args = append(args, "--pprof")
	}
	if c.ConfigFile != "" {
		p, err := filepath.Abs(c.ConfigFile)
		if err != nil {
			return err
		}
		args = append(args, "--config", p)
	}
	env := CaptureEnv(os.Environ())
	if _, ok := env["HANGAR_LOG_LEVEL"]; !ok {
		env["HANGAR_LOG_LEVEL"] = "info"
	}
	return svc.Install(ctx, Spec{Executable: exe, Args: args, Env: env, OutputFile: LogFile(c.Paths)})
}

// Uninstall stops the service and removes its unit.
func (c Control) Uninstall(ctx context.Context) error {
	svc, err := c.Service()
	if err != nil {
		return err
	}
	return svc.Uninstall(ctx)
}

// Start starts the installed service.
func (c Control) Start(ctx context.Context) error {
	svc, err := c.Service()
	if err != nil {
		return err
	}
	return svc.Start(ctx)
}

// Stop stops the service until the next login.
func (c Control) Stop(ctx context.Context) error {
	svc, err := c.Service()
	if err != nil {
		return err
	}
	return svc.Stop(ctx)
}

// WaitForServer polls until the service's server answers, or explains how
// to find out why it did not.
func (c Control) WaitForServer(ctx context.Context, timeout time.Duration) (Info, error) {
	deadline := time.Now().Add(timeout)
	for {
		if info, ok := Running(ctx, c.Paths); ok && info.Mode == ModeService {
			return info, nil
		}
		if time.Now().After(deadline) {
			hint := "check the logs: hangar daemon logs"
			if info, ok := Running(ctx, c.Paths); ok {
				hint = "a dashboard started with 'hangar ui' (pid " + strconv.Itoa(info.PID) + ") is running; the service takes over when it exits"
			}
			return Info{}, errdefs.WithHint(errdefs.New(errdefs.KindUnavailable, "the service did not start its server in time"), hint)
		}
		select {
		case <-ctx.Done():
			return Info{}, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// maxTailBytes bounds how much of the log file Tail reads.
const maxTailBytes = 1 << 20

// Tail returns the last n lines of the service log.
func (c Control) Tail(ctx context.Context, n int) ([]string, error) {
	n = min(max(n, 1), 5000)
	svc, err := c.Service()
	if err != nil {
		return nil, err
	}
	if svc.Manager() == "systemd" {
		res, err := c.Run.Run(ctx, execx.Cmd{Name: "journalctl", Args: []string{"--user", "-u", SystemdUnit, "-n", strconv.Itoa(n), "--no-pager", "-o", "short-iso"}})
		if err != nil {
			return nil, err
		}
		return splitLines(res.Stdout), nil
	}
	return tailFile(LogFile(c.Paths), n)
}

func tailFile(path string, n int) ([]string, error) {
	f, err := os.Open(path) //nolint:gosec // hangar's own log file
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "no service log at %s yet", path), "install the service first")
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	start := max(info.Size()-maxTailBytes, 0)
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	if start > 0 {
		// Drop the partial first line.
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			data = data[i+1:]
		}
	}
	lines := splitLines(data)
	return lines[max(len(lines)-n, 0):], nil
}

func splitLines(data []byte) []string {
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		out = append(out, strings.TrimRight(sc.Text(), "\r"))
	}
	return out
}
