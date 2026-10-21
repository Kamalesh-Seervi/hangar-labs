package execx

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
)

// MaxStreamLine bounds one line passed to Stream's callback; longer lines
// are split.
const MaxStreamLine = 16 << 10

// drainTimeout bounds reading output after the command exited.
const drainTimeout = 2 * time.Second

// Stream runs cmd and calls onLine for every line it writes, standard
// output and error merged in the order they were written. It returns the
// exit code: a non-zero code is not an error. Cancelling ctx interrupts the
// command (and kills it after cmd.GracePeriod, default 5s); Stream then
// returns ctx's error.
func Stream(ctx context.Context, cmd Cmd, onLine func(line string)) (int, error) {
	c := exec.CommandContext(ctx, cmd.Name, cmd.Args...) //nolint:gosec // arguments are passed without a shell
	c.Dir = cmd.Dir
	c.Stdin = cmd.Stdin
	if len(cmd.Env) > 0 {
		c.Env = append(os.Environ(), cmd.Env...)
	}
	// One pipe for both streams keeps their lines in order.
	pr, pw, err := os.Pipe()
	if err != nil {
		return -1, err
	}
	c.Stdout, c.Stderr = pw, pw
	grace := cmd.GracePeriod
	if grace <= 0 {
		grace = 5 * time.Second
	}
	isolate(c)
	c.Cancel = func() error { return signalGroup(c.Process, os.Interrupt) }
	c.WaitDelay = grace

	if err := c.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		if errors.Is(err, exec.ErrNotFound) {
			return -1, errdefs.Newf(errdefs.KindNotFound, "%s not found in PATH", cmd.Name)
		}
		return -1, fmt.Errorf("starting %s: %w", cmd.Name, err)
	}
	_ = pw.Close() // the child holds its own copy
	done := make(chan struct{})
	go func() {
		defer close(done)
		readLines(pr, onLine)
	}()
	waitErr := c.Wait()
	if ctx.Err() != nil {
		// Children that ignored the interrupt go down with the group.
		_ = signalGroup(c.Process, killSignal)
	}
	// Background children may keep the pipe open: drain briefly, then stop.
	select {
	case <-done:
	case <-time.After(drainTimeout):
		_ = pr.Close()
		<-done
	}
	_ = pr.Close()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return -1, ctxErr
	}
	var ee *exec.ExitError
	if errors.As(waitErr, &ee) {
		return ee.ExitCode(), nil
	}
	if waitErr != nil {
		return -1, fmt.Errorf("running %s: %w", cmd.Name, waitErr)
	}
	return 0, nil
}

func readLines(r io.Reader, onLine func(string)) {
	br := bufio.NewReaderSize(r, MaxStreamLine)
	for {
		line, err := br.ReadSlice('\n')
		if len(line) > 0 {
			n := len(line)
			if line[n-1] == '\n' {
				n--
				if n > 0 && line[n-1] == '\r' {
					n--
				}
			}
			onLine(string(line[:n]))
		}
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return
		}
	}
}
