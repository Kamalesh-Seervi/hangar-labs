package cli

import (
	"io"
	"strings"
	"testing"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/web"
)

// TestEveryCommandIsInTheDashboard keeps the CLI and the dashboard in step:
// a new command needs a page in web.CLIParity (internal/web/parity.go), or
// an exemption saying why it has none. internal/web checks those pages
// and routes exist.
func TestEveryCommandIsInTheDashboard(t *testing.T) {
	t.Parallel()
	root := newRootCmd(&state{
		streams: IOStreams{In: strings.NewReader(""), Out: io.Discard, ErrOut: io.Discard},
		getenv:  func(string) string { return "" },
	})
	// cobra adds these when it executes; the dashboard sees them too.
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()

	runnable := map[string]bool{}
	for _, c := range webCommands(root) {
		runnable[c.Path] = c.Runnable
		if _, ok := web.CLIParity[c.Path]; c.Runnable && !ok {
			t.Errorf("'hangar %s' has no dashboard feature: add it to web.CLIParity, or exempt it there", c.Path)
		}
	}
	for path := range web.CLIParity {
		run, ok := runnable[path]
		switch {
		case !ok:
			t.Errorf("web.CLIParity lists 'hangar %s', which is not a command", path)
		case !run:
			t.Errorf("web.CLIParity lists 'hangar %s', which only groups other commands", path)
		}
	}
}
