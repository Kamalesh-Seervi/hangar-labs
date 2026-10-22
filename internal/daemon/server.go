// Package daemon runs hangar's long-lived server (the dashboard and the job
// runner, later the AIOps loops) and installs it as a per-user service:
// launchd on macOS, systemd on Linux.
//
// One server runs per hangar home. It holds a lock for its whole life and
// records its address and sign-in token in the run directory, so CLI
// commands such as `hangar ui` can find it.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/app"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/fsutil"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/version"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/web"
)

// Server modes.
const (
	ModeForeground = "foreground" // `hangar ui`
	ModeService    = "service"    // `hangar daemon run`, started by launchd/systemd
)

// Info describes a running server.
type Info struct {
	PID       int       `json:"pid"`
	Address   string    `json:"address"`
	Token     string    `json:"token"`
	Version   string    `json:"version"`
	Mode      string    `json:"mode"`
	StartedAt time.Time `json:"startedAt"`
}

// URL is the dashboard address.
func (i Info) URL() string { return "http://" + i.Address + "/" }

// LoginURL signs a browser in.
func (i Info) LoginURL() string { return "http://" + i.Address + "/login?token=" + i.Token }

func infoPath(p config.Paths) string { return filepath.Join(p.RunDir(), "server.json") }
func lockPath(p config.Paths) string { return filepath.Join(p.RunDir(), "server.lock") }

// Running returns the live server of this hangar home, if any. A run file
// left behind by a crashed server does not count: the server must answer on
// the recorded address with the recorded PID.
func Running(ctx context.Context, p config.Paths) (Info, bool) {
	data, err := os.ReadFile(infoPath(p))
	if err != nil {
		return Info{}, false
	}
	var info Info
	if err := json.Unmarshal(data, &info); err != nil || info.Address == "" || info.Token == "" {
		return Info{}, false
	}
	if pid, ok := probe(ctx, info.Address); !ok || pid != info.PID {
		return Info{}, false
	}
	return info, true
}

// probe asks the server at addr for its PID. It never uses a proxy.
func probe(ctx context.Context, addr string) (int, bool) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/healthz", nil)
	if err != nil {
		return 0, false
	}
	client := &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		return 0, false
	}
	defer func() { _ = resp.Body.Close() }()
	var h web.Health
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&h) != nil {
		return 0, false
	}
	return h.PID, h.Status == "ok"
}

// ServeOptions configure Serve.
type ServeOptions struct {
	// Address is the loopback host:port to listen on; port 0 picks a free one.
	Address string
	Mode    string
	Pprof   bool
	// ScanInterval is how often running labs are scanned for problems;
	// zero disables background scans.
	ScanInterval time.Duration
	// Ready, if set, runs once the server accepts connections. loginURL is a
	// single-use sign-in link for opening a browser.
	Ready func(info Info, loginURL string)
	// Control, if set, gives the dashboard the service controls.
	Control *Control
	// Commands describe the CLI for the dashboard's console and palette.
	Commands []web.Command
}

// DefaultScanInterval is how often the server checks labs for problems.
const DefaultScanInterval = time.Minute

// Serve runs the server until ctx ends. If another server already runs for
// this hangar home, it fails with KindAlreadyExists.
func Serve(ctx context.Context, a *app.App, o ServeOptions) error {
	if err := config.ValidateLoopbackAddress(o.Address); err != nil {
		return errdefs.WithHint(errdefs.Wrap(errdefs.KindInvalidArgument, err),
			"the dashboard listens on loopback only, for example 127.0.0.1:4264")
	}
	if err := a.Paths.Ensure(); err != nil {
		return err
	}
	lock, err := acquire(ctx, a, o.Mode)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if info, ok := Running(ctx, a.Paths); ok {
			return errdefs.WithHint(errdefs.Newf(errdefs.KindAlreadyExists,
				"a hangar server is already running at %s (pid %d, %s)", info.URL(), info.PID, info.Mode),
				"run 'hangar ui' to open it")
		}
		return errdefs.WithHint(errdefs.Wrap(errdefs.KindConflict, err), "another hangar server is starting; try again in a moment")
	}
	defer func() { _ = lock.Unlock() }()

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", o.Address)
	if err != nil {
		return errdefs.WithHint(errdefs.Wrap(errdefs.KindUnavailable, fmt.Errorf("listening on %s: %w", o.Address, err)),
			"choose another address with --addr (127.0.0.1:0 picks a free port) or set ui.address in the config")
	}
	wo := web.Options{Pprof: o.Pprof, Mode: o.Mode, Commands: o.Commands}
	if o.Control != nil {
		wo.Service = webControl{*o.Control}
	}
	if exe, err := Executable(exec.LookPath); err == nil {
		wo.Executable = exe
	}
	srv, err := web.New(a, ln.Addr().String(), wo)
	if err != nil {
		_ = ln.Close()
		return err
	}
	info := Info{
		PID: os.Getpid(), Address: ln.Addr().String(), Token: srv.Token(), Version: version.Get().Version,
		Mode: o.Mode, StartedAt: time.Now().UTC().Truncate(time.Second),
	}
	data, err := json.MarshalIndent(info, "", "  ")
	if err == nil {
		err = fsutil.WriteFileAtomic(infoPath(a.Paths), append(data, '\n'), 0o600)
	}
	if err != nil {
		_ = ln.Close()
		return fmt.Errorf("recording the server address: %w", err)
	}
	defer func() { _ = os.Remove(infoPath(a.Paths)) }()

	// Start the job runner now so jobs cut short by a crash are marked as such.
	if _, err := a.Jobs(ctx); err != nil {
		a.Log.Warn("job runner unavailable", "err", err)
	}
	a.Log.Info("hangar server listening", "url", info.URL(), "mode", info.Mode, "pid", info.PID)
	scanDone := make(chan struct{})
	sctx, stopScans := context.WithCancel(ctx)
	go func() {
		defer close(scanDone)
		if o.ScanInterval > 0 {
			scanLoop(sctx, a, o.ScanInterval)
		}
	}()
	defer func() {
		stopScans()
		<-scanDone // the caller closes the database next
	}()
	if o.Ready != nil {
		o.Ready(info, srv.NewLoginURL())
	}
	return srv.Serve(ctx, ln)
}

// scanLoop keeps lab problems current, so the dashboard and 'hangar
// problems --no-scan' show issues without a manual scan.
func scanLoop(ctx context.Context, a *app.App, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		sctx, cancel := context.WithTimeout(ctx, every)
		opened, err := a.ScanLabs(sctx)
		cancel()
		if err != nil && ctx.Err() == nil {
			a.Log.Warn("background scan failed", "err", err)
		}
		for i := range opened {
			p := &opened[i]
			a.Log.Info("new problem", "target", p.Target, "severity", p.Severity, "problem", p.Title)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// acquire takes the server lock. A service waits for a server started in a
// terminal to exit and then takes over; `hangar ui` waits only briefly, in
// case another process is just starting.
func acquire(ctx context.Context, a *app.App, mode string) (*fsutil.FileLock, error) {
	owner := "hangar server (pid " + strconv.Itoa(os.Getpid()) + ")"
	if mode != ModeService {
		lctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		return fsutil.Lock(lctx, lockPath(a.Paths), owner)
	}
	lock, err := fsutil.TryLock(lockPath(a.Paths), owner)
	if err == nil || !errdefs.IsConflict(err) {
		return lock, err
	}
	a.Log.Info("another hangar server is running; waiting for it to exit", "holder", fsutil.Holder(lockPath(a.Paths)))
	return fsutil.Lock(ctx, lockPath(a.Paths), owner)
}

// LoginURL asks a running server for a single-use sign-in link.
func LoginURL(ctx context.Context, info Info) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+info.Address+web.LoginLinkPath, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+info.Token)
	client := &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		return "", errdefs.Wrap(errdefs.KindUnavailable, fmt.Errorf("contacting the hangar server: %w", err))
	}
	defer func() { _ = resp.Body.Close() }()
	var body struct {
		URL string `json:"url"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&body) != nil || body.URL == "" {
		return "", errdefs.Newf(errdefs.KindUnavailable, "the hangar server refused a sign-in link (HTTP %d)", resp.StatusCode)
	}
	return body.URL, nil
}
