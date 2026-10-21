//go:build unix

package mcphub

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/config"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
)

const helperSecret = "s3cret-helper-token-0042"

func helperHub(t *testing.T, servers map[string]config.MCPServerConfig) *Hub {
	t.Helper()
	h := New(func(_ context.Context, ref string) (string, error) {
		if ref == "keychain:mcp-helper-token" {
			return helperSecret, nil
		}
		return "", errdefs.Newf(errdefs.KindNotFound, "no keychain entry for %s", ref)
	}, nil)
	h.Sync(servers)
	t.Cleanup(func() { _ = h.Close() })
	return h
}

func helperConfig(t *testing.T, mode string) config.MCPServerConfig {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return config.MCPServerConfig{
		Command: exe, Dir: t.TempDir(), Local: true,
		Env: map[string]string{helperEnv: mode, "HELPER_TOKEN": "keychain:mcp-helper-token"},
	}
}

// helperIDs parses whoami's output.
func helperIDs(t *testing.T, text string) (pid, child int, dir, tokenSHA string) {
	t.Helper()
	if _, err := fmt.Sscanf(text, "pid=%d child=%d dir=%s token-sha=%s", &pid, &child, &dir, &tokenSHA); err != nil {
		t.Fatalf("whoami = %q: %v", text, err)
	}
	return pid, child, dir, tokenSHA
}

// alive reports whether a process exists and is not a zombie.
func alive(pid int) bool {
	if err := syscall.Kill(pid, 0); err != nil {
		return false
	}
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return false // ps exits non-zero for unknown processes
	}
	return !strings.HasPrefix(strings.TrimSpace(string(out)), "Z")
}

func TestStdioServer(t *testing.T) {
	t.Parallel()
	cfg := helperConfig(t, "serve")
	h := helperHub(t, map[string]config.MCPServerConfig{"helper": cfg})
	ctx := t.Context()

	tools, err := h.Tools(ctx, "helper")
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 2 || tools[1].Name != "whoami" || !tools[1].ReadOnly || tools[0].ReadOnly {
		t.Fatalf("tools = %+v", tools)
	}
	text, _, err := h.Call(ctx, "helper", "whoami", nil)
	if err != nil {
		t.Fatal(err)
	}
	pid, child, dir, tokenSHA := helperIDs(t, text)
	wantDir, _ := filepath.EvalSymlinks(cfg.Dir)
	if got, _ := filepath.EvalSymlinks(dir); got != wantDir {
		t.Fatalf("the server runs in %s, want %s", dir, wantDir)
	}
	if want := fmt.Sprintf("%x", sha256.Sum256([]byte(helperSecret))); tokenSHA != want {
		t.Fatal("the server did not get the resolved token")
	}
	if pid == os.Getpid() || !alive(pid) || !alive(child) {
		t.Fatalf("pid %d, child %d", pid, child)
	}
	if text, _, err := h.Call(ctx, "helper", "leak", nil); err != nil || strings.Contains(text, helperSecret) || text != "token=[REDACTED]" {
		t.Fatalf("leak = %q, %v", text, err)
	}
	if st := h.Status("helper"); st.State != StateConnected || st.ServerName != "helper" || st.ServerVersion != "1.2.3" || st.ReadOnly != 1 {
		t.Fatalf("status = %+v", st)
	}

	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the server and its child to exit", func() bool { return !alive(pid) && !alive(child) })
}

func TestStdioServerKilledIsRestarted(t *testing.T) {
	t.Parallel()
	h := helperHub(t, map[string]config.MCPServerConfig{"helper": helperConfig(t, "serve")})
	ctx := t.Context()
	text, _, err := h.Call(ctx, "helper", "whoami", nil)
	if err != nil {
		t.Fatal(err)
	}
	pid, child, _, _ := helperIDs(t, text)
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the hub to notice", func() bool { return h.Status("helper").State == StateError })
	// The killed server's helper does not survive it.
	waitFor(t, "the orphaned child to be killed", func() bool { return !alive(child) })

	text, _, err = h.Call(ctx, "helper", "whoami", nil)
	if err != nil {
		t.Fatal(err)
	}
	pid2, child2, _, _ := helperIDs(t, text)
	if pid2 == pid {
		t.Fatal("expected a new server process")
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the new server to exit", func() bool { return !alive(pid2) && !alive(child2) })
}

func TestStdioServerThatExits(t *testing.T) {
	t.Parallel()
	h := helperHub(t, map[string]config.MCPServerConfig{"crash": helperConfig(t, "crash")})
	_, err := h.Tools(t.Context(), "crash")
	if !errdefs.Is(err, errdefs.KindFailedPrecondition) {
		t.Fatalf("err = %v", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "server output:") || !strings.Contains(msg, "fatal: the token [REDACTED] was rejected") || strings.Contains(msg, helperSecret) {
		t.Fatalf("err = %s", msg)
	}
	if hints := strings.Join(errdefs.Hints(err), " "); !strings.Contains(hints, "run the command yourself") {
		t.Fatalf("hints = %s", hints)
	}
	if st := h.Status("crash"); st.State != StateError || strings.Contains(st.LastError, helperSecret) {
		t.Fatalf("status = %+v", st)
	}
}

func TestStdioCommandNotFound(t *testing.T) {
	t.Parallel()
	h := helperHub(t, map[string]config.MCPServerConfig{
		"missing": {Command: "hangar-test-no-such-mcp-server"},
		"nodir":   {Command: "sleep", Dir: filepath.Join(t.TempDir(), "gone")},
	})
	_, err := h.Tools(t.Context(), "missing")
	if !errdefs.IsNotFound(err) || !strings.Contains(strings.Join(errdefs.Hints(err), " "), "absolute path") {
		t.Fatalf("missing command = %v (hints %v)", err, errdefs.Hints(err))
	}
	_, err = h.Tools(t.Context(), "nodir")
	if !errdefs.IsNotFound(err) || !strings.Contains(strings.Join(errdefs.Hints(err), " "), "dir must be an existing directory") {
		t.Fatalf("missing dir = %v (hints %v)", err, errdefs.Hints(err))
	}
}

func TestStdioCloseIsPrompt(t *testing.T) {
	t.Parallel()
	h := helperHub(t, map[string]config.MCPServerConfig{"helper": helperConfig(t, "serve")})
	if _, err := h.Tools(t.Context(), "helper"); err != nil {
		t.Fatal(err)
	}
	// Closing its input ends a well-behaved server: no SIGTERM needed.
	start := time.Now()
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d >= terminateAfter {
		t.Fatalf("Close took %s", d)
	}
}
