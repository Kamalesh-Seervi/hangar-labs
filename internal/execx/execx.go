// Package execx runs external commands (docker, podman, crc, tofu, ...) with
// timeouts, bounded output capture and typed errors, behind an interface that
// tests can fake.
package execx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
)

// Cmd describes a command to run. Arguments are passed verbatim (never through
// a shell), so untrusted values cannot inject commands.
type Cmd struct {
	Name  string
	Args  []string
	Env   []string // extra KEY=VALUE pairs appended to the current environment
	Dir   string
	Stdin io.Reader
	// GracePeriod, when positive, stops the command gently on cancellation:
	// it runs in its own process group, so a terminal Ctrl-C reaches only
	// hangar, which sends it a single interrupt and kills it only if it is
	// still running GracePeriod later. Use it for tools that clean up when
	// interrupted, such as releasing a state lock.
	GracePeriod time.Duration
}

// String renders the command for logs and error messages.
func (c Cmd) String() string { return strings.TrimSpace(c.Name + " " + strings.Join(c.Args, " ")) }

// Result is the captured outcome of a command.
type Result struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
}

// Runner runs commands.
type Runner interface {
	Run(ctx context.Context, cmd Cmd) (Result, error)
	LookPath(name string) (string, error)
}

// ExitError reports a command that ran but exited non-zero.
type ExitError struct {
	Cmd    Cmd
	Result Result
}

func (e *ExitError) Error() string {
	msg := FirstLine(e.Result.Stderr)
	if msg == "" {
		msg = FirstLine(e.Result.Stdout)
	}
	if msg == "" {
		return fmt.Sprintf("%s: exit status %d", e.Cmd.Name, e.Result.ExitCode)
	}
	return fmt.Sprintf("%s: %s", e.Cmd.Name, msg)
}

// MaxOutput bounds captured stdout and stderr each, so a runaway command
// cannot exhaust memory.
const MaxOutput = 16 << 20

// OS runs real processes.
type OS struct{}

// LookPath implements Runner.
func (OS) LookPath(name string) (string, error) {
	p, err := exec.LookPath(name)
	if err != nil {
		return "", errdefs.Newf(errdefs.KindNotFound, "%s not found in PATH", name)
	}
	return p, nil
}

// Run implements Runner.
func (OS) Run(ctx context.Context, cmd Cmd) (Result, error) {
	c := exec.CommandContext(ctx, cmd.Name, cmd.Args...) //nolint:gosec // arguments are passed without a shell
	c.Dir = cmd.Dir
	c.Stdin = cmd.Stdin
	if len(cmd.Env) > 0 {
		c.Env = append(os.Environ(), cmd.Env...)
	}
	stdout := &cappedBuffer{limit: MaxOutput}
	stderr := &cappedBuffer{limit: MaxOutput}
	c.Stdout, c.Stderr = stdout, stderr
	c.WaitDelay = 2 * time.Second // don't hang on inherited pipes after cancellation
	if cmd.GracePeriod > 0 {
		isolate(c)
		c.Cancel = func() error { return c.Process.Signal(os.Interrupt) }
		c.WaitDelay = cmd.GracePeriod
	}

	err := c.Run()
	res := Result{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	if err == nil {
		return res, nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return res, fmt.Errorf("%s: %w", cmd.Name, ctxErr)
	}
	if errors.Is(err, exec.ErrNotFound) {
		return res, errdefs.Newf(errdefs.KindNotFound, "%s not found in PATH", cmd.Name)
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.ExitCode = ee.ExitCode()
		return res, &ExitError{Cmd: cmd, Result: res}
	}
	return res, fmt.Errorf("running %s: %w", cmd.Name, err)
}

// FirstLine returns the first non-empty, trimmed line of b.
func FirstLine(b []byte) string {
	for line := range strings.SplitSeq(string(b), "\n") {
		if s := strings.TrimSpace(line); s != "" {
			return s
		}
	}
	return ""
}

type cappedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.buf.Len(); room > 0 {
		if len(p) > room {
			b.buf.Write(p[:room])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil // keep draining so the child never blocks
}

func (b *cappedBuffer) Bytes() []byte { return b.buf.Bytes() }
