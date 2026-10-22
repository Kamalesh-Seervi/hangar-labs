package execx

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

// Fake is a scripted Runner for tests. Responses are keyed by the command line
// (Cmd.String()); commands of binaries not marked Installed fail with KindNotFound.
type Fake struct {
	mu        sync.Mutex
	responses map[string]FakeResponse
	paths     map[string]string
	calls     []string
	inputs    []string
}

// FakeResponse is the scripted outcome of one command line.
type FakeResponse struct {
	Stdout   string
	Stderr   string
	ExitCode int
	Err      error
}

// NewFake returns an empty fake.
func NewFake() *Fake {
	return &Fake{responses: map[string]FakeResponse{}, paths: map[string]string{}}
}

// On scripts the response for a command line such as "docker context show".
func (f *Fake) On(cmdline string, r FakeResponse) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.responses[cmdline] = r
	return f
}

// Installed makes LookPath succeed for the given binaries.
func (f *Fake) Installed(names ...string) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, n := range names {
		f.paths[n] = "/usr/local/bin/" + n
	}
	return f
}

// Calls returns the command lines run so far.
func (f *Fake) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// Inputs returns the stdin passed to each call (aligned with Calls).
func (f *Fake) Inputs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.inputs...)
}

// LookPath implements Runner.
func (f *Fake) LookPath(name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p, ok := f.paths[name]; ok {
		return p, nil
	}
	return "", errdefs.Newf(errdefs.KindNotFound, "%s not found in PATH", name)
}

// Run implements Runner.
func (f *Fake) Run(ctx context.Context, cmd Cmd) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	line := cmd.String()
	var input string
	if cmd.Stdin != nil {
		b, err := io.ReadAll(cmd.Stdin)
		if err != nil {
			return Result{}, err
		}
		input = string(b)
	}
	f.mu.Lock()
	f.calls = append(f.calls, line)
	f.inputs = append(f.inputs, input)
	r, ok := f.responses[line]
	_, installed := f.paths[cmd.Name]
	f.mu.Unlock()
	if !installed {
		return Result{}, errdefs.Newf(errdefs.KindNotFound, "%s not found in PATH", cmd.Name)
	}
	if !ok {
		return Result{}, fmt.Errorf("execx.Fake: unexpected command %q", line)
	}
	res := Result{Stdout: []byte(r.Stdout), Stderr: []byte(r.Stderr), ExitCode: r.ExitCode}
	if r.Err != nil {
		return res, r.Err
	}
	if r.ExitCode != 0 {
		return res, &ExitError{Cmd: cmd, Result: res}
	}
	return res, nil
}

// Line builds a Fake key: Line("docker", "info") == "docker info".
func Line(name string, args ...string) string {
	return strings.TrimSpace(name + " " + strings.Join(args, " "))
}
