package execx

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
)

func TestOSRunSuccessAndExitError(t *testing.T) {
	t.Parallel()
	var r OS
	res, err := r.Run(t.Context(), Cmd{Name: "sh", Args: []string{"-c", "echo out; echo err >&2"}})
	if err != nil || strings.TrimSpace(string(res.Stdout)) != "out" || strings.TrimSpace(string(res.Stderr)) != "err" {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	_, err = r.Run(t.Context(), Cmd{Name: "sh", Args: []string{"-c", "echo 'Cannot connect to the Docker daemon' >&2; exit 3"}})
	var ee *ExitError
	if !errors.As(err, &ee) || ee.Result.ExitCode != 3 || !strings.Contains(err.Error(), "Cannot connect") {
		t.Fatalf("err = %v", err)
	}
}

func TestOSRunNotFoundAndTimeout(t *testing.T) {
	t.Parallel()
	var r OS
	if _, err := r.Run(t.Context(), Cmd{Name: "definitely-not-a-binary-hangar"}); !errdefs.IsNotFound(err) {
		t.Fatalf("missing binary err = %v", err)
	}
	if _, err := r.LookPath("definitely-not-a-binary-hangar"); !errdefs.IsNotFound(err) {
		t.Fatalf("LookPath err = %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := r.Run(ctx, Cmd{Name: "sleep", Args: []string{"10"}})
	if !errdefs.Is(err, errdefs.KindDeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Fatalf("timeout err = %v after %v", err, time.Since(start))
	}
}

func TestOSRunGracePeriod(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	script := `trap 'echo released; exit 0' INT; while :; do sleep 0.05; done`
	res, err := OS{}.Run(ctx, Cmd{Name: "sh", Args: []string{"-c", script}, GracePeriod: 10 * time.Second})
	if !errdefs.Is(err, errdefs.KindDeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if got := strings.TrimSpace(string(res.Stdout)); got != "released" {
		t.Fatalf("the command was not interrupted gracefully: stdout = %q", got)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v: the command was killed after the grace period instead", d)
	}
}

func TestCappedBuffer(t *testing.T) {
	t.Parallel()
	b := &cappedBuffer{limit: 4}
	n, err := b.Write([]byte("abcdef"))
	if n != 6 || err != nil || string(b.Bytes()) != "abcd" {
		t.Fatalf("n=%d err=%v buf=%q", n, err, b.Bytes())
	}
	_, _ = b.Write([]byte("gh"))
	if string(b.Bytes()) != "abcd" {
		t.Fatalf("buf=%q", b.Bytes())
	}
}

func TestFirstLine(t *testing.T) {
	t.Parallel()
	if got := FirstLine([]byte("\n\n  hello \nworld")); got != "hello" {
		t.Fatalf("FirstLine = %q", got)
	}
}

func TestFake(t *testing.T) {
	t.Parallel()
	f := NewFake().Installed("docker").
		On(Line("docker", "context", "show"), FakeResponse{Stdout: "colima\n"}).
		On(Line("docker", "info"), FakeResponse{Stderr: "daemon down", ExitCode: 1})
	res, err := f.Run(t.Context(), Cmd{Name: "docker", Args: []string{"context", "show"}})
	if err != nil || string(res.Stdout) != "colima\n" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	var ee *ExitError
	if _, err := f.Run(t.Context(), Cmd{Name: "docker", Args: []string{"info"}}); !errors.As(err, &ee) {
		t.Fatalf("err = %v", err)
	}
	if _, err := f.Run(t.Context(), Cmd{Name: "podman", Args: []string{"info"}}); !errdefs.IsNotFound(err) {
		t.Fatalf("uninstalled err = %v", err)
	}
	if len(f.Calls()) != 3 {
		t.Fatalf("calls = %v", f.Calls())
	}
}
