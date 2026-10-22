package web

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/execx"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/jobs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/web/views"
)

// Command describes one CLI command, for the console and the palette. The
// cli package builds the list from its command tree.
type Command struct {
	// Path is the command without "hangar", e.g. "ai add".
	Path     string        `json:"path"`
	Short    string        `json:"short"`
	Use      string        `json:"use"`
	Flags    []CommandFlag `json:"flags,omitempty"`
	Runnable bool          `json:"runnable"`
}

// CommandFlag is one flag of a command.
type CommandFlag struct {
	Name      string `json:"name"`
	Shorthand string `json:"shorthand,omitempty"`
	Usage     string `json:"usage"`
	Default   string `json:"default,omitempty"`
	Bool      bool   `json:"bool,omitempty"`
}

// ServiceStatus is the background service's state.
type ServiceStatus struct {
	Manager, Unit, State, Logs string
	Installed, Loaded, Running bool
	PID                        int
}

// ServiceControl manages the background service; the daemon package
// provides it (web cannot import daemon).
type ServiceControl interface {
	Status(ctx context.Context) (ServiceStatus, error)
	Install(ctx context.Context) error
	Uninstall(ctx context.Context) error
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	Tail(ctx context.Context, lines int) ([]string, error)
}

// Console job conventions.
const (
	consoleKind    = "console"
	consoleCmdStep = "$"
	consoleOutStep = "out"
	consoleRef     = "console/"
	chatRef        = "chat/"
	// maxConsoleRuns bounds concurrent console commands.
	maxConsoleRuns = 4
	// maxConsoleLines bounds the output kept per command.
	maxConsoleLines = 20000
)

// consoleBlocked are commands that cannot run from the console: they are
// servers themselves, or read a terminal.
var consoleBlocked = map[string]string{
	"ui":         "the dashboard is already running",
	"daemon run": "it runs the server this dashboard is",
	"mcp":        "it serves MCP over stdio for AI clients; see the MCP page",
}

type consoleState struct {
	mu      sync.Mutex
	running int
}

// splitArgs splits a command line like a POSIX shell does for words:
// whitespace separates, single quotes are literal, double quotes allow \"
// and \\, a backslash escapes outside quotes. Nothing else is interpreted:
// no variables, globs, pipes or redirections.
func splitArgs(line string) ([]string, error) {
	var args []string
	var cur strings.Builder
	inWord, quote := false, rune(0)
	escaped := false
	for _, r := range line {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped, inWord = false, true
		case quote == '\'':
			if r == '\'' {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case quote == '"':
			switch r {
			case '"':
				quote = 0
			case '\\':
				escaped = true
			default:
				cur.WriteRune(r)
			}
		case r == '\\':
			escaped, inWord = true, true
		case r == '\'' || r == '"':
			quote, inWord = r, true
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			if inWord {
				args = append(args, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, errdefs.New(errdefs.KindInvalidArgument, "unterminated quote")
	}
	if escaped {
		return nil, errdefs.New(errdefs.KindInvalidArgument, "trailing backslash")
	}
	if inWord {
		args = append(args, cur.String())
	}
	return args, nil
}

// commandPath finds the longest known command at the start of args.
func (s *Server) commandPath(args []string) (string, bool) {
	known := map[string]bool{}
	for _, c := range s.opts.Commands {
		known[c.Path] = true
	}
	var words []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			break
		}
		words = append(words, a)
	}
	for n := len(words); n > 0; n-- {
		if p := strings.Join(words[:n], " "); known[p] {
			return p, true
		}
	}
	return "", false
}

// checkConsoleArgs validates a console command against the CLI's commands.
func (s *Server) checkConsoleArgs(args []string) error {
	if len(args) == 0 {
		return errdefs.New(errdefs.KindInvalidArgument, "type a command, for example: status")
	}
	if args[0] == "help" || args[0] == "--help" || args[0] == "-h" || args[0] == "version" {
		return nil
	}
	path, ok := s.commandPath(args)
	if !ok {
		return errdefs.WithHint(errdefs.Newf(errdefs.KindInvalidArgument, "unknown command %q", args[0]),
			"press Tab for suggestions, or run: help")
	}
	if why, blocked := consoleBlocked[path]; blocked && (path != "mcp" || len(args) == 1 || strings.HasPrefix(args[1], "-")) {
		return errdefs.Newf(errdefs.KindInvalidArgument, "'hangar %s' cannot run here: %s", path, why)
	}
	return nil
}

// executable is the hangar binary console commands and MCP clients run.
func (s *Server) executable() (string, error) {
	if s.opts.Executable != "" {
		return s.opts.Executable, nil
	}
	return os.Executable()
}

// runHangar runs `hangar args…` as a console job.
func (s *Server) runHangar(ctx context.Context, args []string, dir, labName, stdin string) (jobs.Job, error) {
	exe, err := s.executable()
	if err != nil {
		return jobs.Job{}, err
	}
	if dir == "" {
		dir, _ = os.UserHomeDir()
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return jobs.Job{}, errdefs.Newf(errdefs.KindInvalidArgument, "working directory %s does not exist", dir)
	}
	s.console.mu.Lock()
	if s.console.running >= maxConsoleRuns {
		s.console.mu.Unlock()
		return jobs.Job{}, errdefs.WithHint(errdefs.Newf(errdefs.KindConflict, "%d commands are already running", maxConsoleRuns), "wait for one to finish, or stop one")
	}
	s.console.running++
	s.console.mu.Unlock()
	release := func() {
		s.console.mu.Lock()
		s.console.running--
		s.console.mu.Unlock()
	}
	runner, err := s.app.Jobs(ctx)
	if err != nil {
		release()
		return jobs.Job{}, err
	}
	line := "hangar " + quoteArgs(args)
	env := []string{"FORCE_COLOR=1", "COLUMNS=140", "HANGAR_NO_BROWSER=1"}
	if labName != "" {
		env = append(env, "HANGAR_LAB="+labName)
	}
	if home := s.app.Getenv("HANGAR_HOME"); home != "" {
		env = append(env, "HANGAR_HOME="+home)
	}
	if cfg := s.app.ConfigStore().Path(); cfg != s.app.Paths.ConfigFile() {
		args = append([]string{"--config", cfg}, args...)
	}
	job, err := runner.Start(ctx, jobs.Spec{Kind: consoleKind, Lab: labName, Ref: consoleRef + line}, func(ctx context.Context, rep *jobs.Reporter) error {
		defer release()
		rep.Info(consoleCmdStep, line)
		lines := 0
		cmd := execx.Cmd{Name: exe, Args: args, Env: env, Dir: dir}
		if stdin != "" {
			cmd.Stdin = strings.NewReader(stdin + "\n")
		}
		code, err := execx.Stream(ctx, cmd, func(l string) {
			lines++
			switch {
			case lines < maxConsoleLines:
				rep.Info(consoleOutStep, l)
			case lines == maxConsoleLines:
				rep.Warn("", fmt.Sprintf("output truncated after %d lines", maxConsoleLines))
			}
		})
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("exited with status %d", code)
		}
		return nil
	})
	if err != nil {
		release()
	}
	return job, err
}

func quoteArgs(args []string) string {
	out := make([]string, len(args))
	for i, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\"'\\$`|&;<>(){}*?") {
			out[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		} else {
			out[i] = a
		}
	}
	return strings.Join(out, " ")
}

func (s *Server) consolePage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	v := views.ConsoleView{Lab: q.Get("lab"), Dir: q.Get("dir")}
	labs := s.labs(ctx)
	for i := range labs {
		l := &labs[i]
		v.Labs = append(v.Labs, l.Name)
	}
	if v.Lab == "" && q.Get("lab") == "" {
		v.Lab = s.currentLabName(r, labs)
	}
	if v.Dir == "" {
		for i := range labs {
			l := &labs[i]
			if l.Name == v.Lab && l.BlueprintPath != "" {
				v.Dir = filepath.Dir(l.BlueprintPath)
			}
		}
	}
	if v.Dir == "" {
		v.Dir, _ = os.UserHomeDir()
	}
	v.Recent = s.jobRows(ctx, jobs.ListOptions{Kind: consoleKind, Limit: 12})
	v.Examples = []string{"status", "problems", "ai list", "ai models", "jobs list", "doctor", "module list", "cloudrun list", "targets", "mcp config --client vscode", "plan", "version"}
	s.render(w, r, http.StatusOK, views.ConsolePage(s.page(r, "Console", "console"), v))
}

// consoleRun runs one console command line.
func (s *Server) consoleRun(w http.ResponseWriter, r *http.Request) {
	line := strings.TrimSpace(r.PostFormValue("cmd"))
	args, err := splitArgs(line)
	if err == nil && len(args) > 0 && args[0] == "hangar" {
		args = args[1:]
	}
	if err == nil {
		err = s.checkConsoleArgs(args)
	}
	labName := r.PostFormValue("lab")
	if labName != "" && !config.ValidName(labName) {
		err = errdefs.Newf(errdefs.KindInvalidArgument, "invalid lab %q", labName)
	}
	display := "hangar " + strings.TrimPrefix(line, "hangar ")
	if err != nil {
		s.render(w, r, http.StatusOK, views.ConsoleError(display, err.Error()))
		return
	}
	job, err := s.runHangar(r.Context(), args, r.PostFormValue("dir"), labName, r.PostFormValue("stdin"))
	s.audit(r.Context(), "", "console", map[string]any{"command": quoteArgs(args)}, err)
	if err != nil {
		s.render(w, r, http.StatusOK, views.ConsoleError(display, err.Error()))
		return
	}
	s.render(w, r, http.StatusOK, views.ConsoleRun(display, job.ID))
}

// commandsJSON serves the CLI's command tree for console completion.
func (s *Server) commandsJSON(w http.ResponseWriter, r *http.Request) {
	cmds := make([]Command, 0, len(s.opts.Commands))
	for _, c := range s.opts.Commands {
		if _, blocked := consoleBlocked[c.Path]; blocked && c.Path != "mcp" {
			continue
		}
		cmds = append(cmds, c)
	}
	slices.SortFunc(cmds, func(a, b Command) int { return strings.Compare(a.Path, b.Path) })
	w.Header().Set("Cache-Control", "private, max-age=300")
	s.writeJSON(w, r, cmds, nil)
}
