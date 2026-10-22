package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/app"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/mcphub"
)

func newMCPServerCmd(st *state) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "server",
		Aliases: []string{"servers"},
		Short:   "Give hangar's AI agent the tools of external MCP servers",
		Long: `Connect hangar's AI agent to external MCP servers, such as GitHub, your
documentation or a ticketing system, so that investigations can use their
tools.

hangar starts stdio servers itself (directly, never through a shell) and
reaches Streamable HTTP servers by URL. Tools a server marks read-only, or
that match --read-only, run directly. Every other tool only files a proposal
that a person approves with 'hangar approve', like hangar's own changes, and
only labs get them. Tool output is redacted and treated as untrusted data,
and every call is audited.

A server serves every lab unless --targets says otherwise; attached clusters
must be listed (or "*"), and those with a local-only data policy only use
servers marked --local. Credentials live in the OS keychain ('hangar mcp
server login'); the config file only references them.`,
		Example: `  hangar mcp server add github --command docker --arg run --arg -i --arg --rm \
      --arg -e --arg GITHUB_PERSONAL_ACCESS_TOKEN --arg ghcr.io/github/github-mcp-server
  hangar mcp server login github --env GITHUB_PERSONAL_ACCESS_TOKEN
  hangar mcp server add docs --url https://mcp.example.com/mcp --targets '*' --deny 'delete_*'
  hangar mcp server login docs --header Authorization --bearer
  hangar mcp server test
  hangar mcp server tools github`,
	}
	cmd.AddCommand(newMCPServerAddCmd(st), newMCPServerListCmd(st), newMCPServerRemoveCmd(st),
		newMCPServerTestCmd(st), newMCPServerToolsCmd(st), newMCPServerLoginCmd(st))
	return cmd
}

func newMCPServerAddCmd(st *state) *cobra.Command {
	var (
		command, dir, url, timeout                         string
		args, env, headers, targets, allow, deny, readOnly []string
		local, disabled                                    bool
	)
	cmd := &cobra.Command{
		Use:   "add NAME (--command CMD [--arg A]... [--env K=V]... [--dir D] | --url URL [--header K=V]...)",
		Short: "Add or update an external MCP server",
		Long: `Add an external MCP server, or update one: only the flags you give change.

--command makes it a stdio server and --url a Streamable HTTP server
(switching drops the other kind's settings). --env and --header add or
replace values (KEY= removes one); their values are literals or secret
references (keychain:NAME, env:VAR). Store credentials with 'hangar mcp
server login' rather than on the command line.

--allow, --deny and --read-only take path.Match patterns on the server's tool
names, such as 'get_*'. Tools the server annotates as read-only, and those
matching --read-only, run without approval.`,
		Example: `  hangar mcp server add github --command github-mcp-server --arg stdio --read-only 'get_*' --read-only 'list_*'
  hangar mcp server add docs --url https://mcp.example.com/mcp --header X-Team=platform --targets dev,prod
  hangar mcp server add notes --command /usr/local/bin/notes-mcp --local --targets '*'
  hangar mcp server add github --disabled`,
		Args: oneArg,
		RunE: func(cmd *cobra.Command, a []string) error {
			name, f := a[0], cmd.Flags()
			if f.Changed("command") && f.Changed("url") {
				return errdefs.WithHint(errdefs.New(errdefs.KindInvalidArgument, "--command and --url are mutually exclusive"),
					"a server is either a stdio command or a Streamable HTTP URL")
			}
			cur, exists := st.app.Config().MCP.Servers[name]
			s := cur
			switch {
			case f.Changed("command"):
				s.Command, s.URL, s.Headers = command, "", nil
			case f.Changed("url"):
				s.URL, s.Command, s.Args, s.Env, s.Dir, s.Local = url, "", nil, nil, "", false
			case !exists:
				return errdefs.WithHint(errdefs.New(errdefs.KindInvalidArgument, "a new server needs --command (a stdio server) or --url (a Streamable HTTP server)"),
					"see 'hangar mcp server add --help'")
			}
			var err error
			if f.Changed("arg") {
				s.Args = args
			}
			if f.Changed("env") {
				if s.Env, err = setPairs(s.Env, env, "--env", "="); err != nil {
					return err
				}
			}
			if f.Changed("header") {
				if s.Headers, err = setPairs(s.Headers, headers, "--header", ":="); err != nil {
					return err
				}
			}
			if f.Changed("dir") {
				if s.Dir, err = filepath.Abs(dir); err != nil {
					return errdefs.Wrap(errdefs.KindInvalidArgument, err)
				}
			}
			if f.Changed("targets") {
				s.Targets = slices.DeleteFunc(targets, func(t string) bool { return strings.TrimSpace(t) == "" })
				if len(s.Targets) == 0 {
					s.Targets = nil
				}
			}
			if f.Changed("allow") {
				s.Tools.Allow = allow
			}
			if f.Changed("deny") {
				s.Tools.Deny = deny
			}
			if f.Changed("read-only") {
				s.Tools.ReadOnly = readOnly
			}
			if f.Changed("local") {
				s.Local = local
			}
			if f.Changed("timeout") {
				s.Timeout = timeout
			}
			if f.Changed("disabled") {
				s.Disabled = disabled
			}
			if err := st.app.SetMCPServer(name, s); err != nil {
				return err
			}
			verb := "Added"
			if exists {
				verb = "Updated"
			}
			out := st.streams.Out
			views := st.app.MCPServers()
			if i := slices.IndexFunc(views, func(v app.MCPServerView) bool { return v.Name == name }); i >= 0 {
				_, _ = fmt.Fprintf(out, "%s MCP server %s (%s: %s).\n", verb, name, views[i].Transport, mcpEndpoint(&views[i]))
			}
			if s.Disabled {
				_, _ = fmt.Fprintf(out, "It is disabled; enable it with 'hangar mcp server add %s --disabled=false'.\n", name)
				return nil
			}
			login := "--env VAR"
			if s.URL != "" {
				login = "--header Authorization --bearer"
			}
			_, _ = fmt.Fprintf(out, "Check it with 'hangar mcp server test %s'; store a credential with 'hangar mcp server login %s %s'.\n", name, name, login)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&command, "command", "", "command that starts a stdio server (run directly, never through a shell)")
	f.StringArrayVar(&args, "arg", nil, "argument for the command (repeatable, replaces the current arguments)")
	f.StringArrayVar(&env, "env", nil, "environment variable KEY=VALUE for the command; VALUE may be keychain:NAME or env:VAR (repeatable)")
	f.StringVar(&dir, "dir", "", "working directory for the command")
	f.StringVar(&url, "url", "", "Streamable HTTP endpoint of the server")
	f.StringArrayVar(&headers, "header", nil, "header KEY=VALUE sent to the server; VALUE may be keychain:NAME or env:VAR (repeatable)")
	f.StringSliceVar(&targets, "targets", nil, "labs and attached clusters that may use the server, or '*' (default: every lab)")
	f.BoolVar(&local, "local", false, "the stdio server keeps data on this machine (required for local-only clusters)")
	f.StringArrayVar(&allow, "allow", nil, "only allow tools matching this pattern (repeatable)")
	f.StringArrayVar(&deny, "deny", nil, "never allow tools matching this pattern (repeatable)")
	f.StringArrayVar(&readOnly, "read-only", nil, "treat tools matching this pattern as read-only: they run without approval (repeatable)")
	f.StringVar(&timeout, "timeout", "", "bound on connecting and on each tool call, up to 10m (default 30s)")
	f.BoolVar(&disabled, "disabled", false, "keep the server configured but unused")
	return cmd
}

// setPairs applies KEY=VALUE flags to m; "KEY=" removes KEY. seps lists the
// separators accepted, earliest first (headers also take "Name: value").
func setPairs(m map[string]string, pairs []string, flag, seps string) (map[string]string, error) {
	out := maps.Clone(m)
	if out == nil {
		out = map[string]string{}
	}
	for _, p := range pairs {
		i := strings.IndexAny(p, seps)
		if i <= 0 || strings.TrimSpace(p[:i]) == "" {
			return nil, errdefs.WithHint(errdefs.Newf(errdefs.KindInvalidArgument, "%s %q is not KEY=VALUE", flag, p), "for example "+flag+" LOG_LEVEL=info")
		}
		k, v := strings.TrimSpace(p[:i]), strings.TrimSpace(p[i+1:])
		if v == "" {
			delete(out, k)
			continue
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// mcpEndpoint is a server's command line or URL, for tables.
func mcpEndpoint(v *app.MCPServerView) string {
	if v.Command != "" {
		return strings.Join(append([]string{v.Command}, v.Args...), " ")
	}
	return v.URL
}

func newMCPServerListCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List external MCP servers",
		Long:    "List external MCP servers. Credentials appear as their keychain or environment references, never as values.",
		Args:    cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			views := st.app.MCPServers()
			return st.printer.Print(views, func(w io.Writer) error {
				if len(views) == 0 {
					_, err := fmt.Fprintln(w, "No external MCP servers. Add one with 'hangar mcp server add' (see 'hangar mcp server --help').")
					return err
				}
				_, _ = fmt.Fprintln(w, "NAME\tTRANSPORT\tENDPOINT\tTARGETS\tLOCAL\tENABLED\tCREDENTIALS")
				for i := range views {
					v := &views[i]
					targets := strings.Join(v.Targets, ",")
					if targets == "" {
						targets = "labs"
					}
					var refs []string
					for _, m := range []map[string]string{v.Env, v.Headers} {
						for _, k := range slices.Sorted(maps.Keys(m)) {
							if m[k] != app.HiddenValue {
								refs = append(refs, m[k])
							}
						}
					}
					_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", v.Name, v.Transport, truncate(mcpEndpoint(v), 60), targets,
						yesDash(v.Local), yesNo(!v.Disabled), dash(strings.Join(refs, ",")))
				}
				return nil
			})
		},
	}
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func yesDash(b bool) string {
	if b {
		return "yes"
	}
	return "-"
}

func newMCPServerRemoveCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:     "remove NAME",
		Aliases: []string{"rm"},
		Short:   "Remove an external MCP server and the credentials hangar stored for it",
		Args:    oneArg,
		RunE: func(cmd *cobra.Command, a []string) error {
			if err := st.app.RemoveMCPServer(cmd.Context(), a[0]); err != nil {
				return err
			}
			_, err := fmt.Fprintf(st.streams.Out, "Removed MCP server %s.\n", a[0])
			return err
		},
	}
}

// mcpTestResult is the outcome of testing one server.
type mcpTestResult struct {
	Server   string        `json:"server"`
	OK       bool          `json:"ok"`
	Disabled bool          `json:"disabled,omitempty"`
	Error    string        `json:"error,omitempty"`
	Hints    []string      `json:"hints,omitempty"`
	Status   mcphub.Status `json:"status"`
	err      error
}

func newMCPServerTestCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:   "test [NAME]",
		Short: "Connect to external MCP servers and list their tools",
		Long: `Connect to one external MCP server, or to all (disabled ones too), list its
tools and disconnect, reporting how long that took.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, a []string) error {
			servers := st.app.Config().MCP.Servers
			names := slices.Sorted(maps.Keys(servers))
			if len(a) == 1 {
				if _, ok := servers[a[0]]; !ok {
					return errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "MCP server %q is not configured", a[0]), "list them with 'hangar mcp server list'")
				}
				names = a
			}
			if len(names) == 0 {
				return errdefs.WithHint(errdefs.New(errdefs.KindFailedPrecondition, "no external MCP servers are configured"), "add one with 'hangar mcp server add'")
			}
			results := testMCPServers(cmd.Context(), st.app, names, servers)
			var failed []error
			for i := range results {
				if !results[i].OK {
					failed = append(failed, results[i].err)
				}
			}
			if err := st.printer.Print(results, func(w io.Writer) error {
				s := st.printer.Style
				for i := range results {
					r := &results[i]
					label := r.Server
					if r.Disabled {
						label += " (disabled)"
					}
					if !r.OK {
						_, _ = fmt.Fprintf(w, "%s %s: %s\n", s.Red("✗"), label, r.Error)
						for _, h := range r.Hints {
							_, _ = fmt.Fprintf(w, "    %s %s\n", s.Cyan("Hint:"), h)
						}
						continue
					}
					server := ""
					if r.Status.ServerName != "" {
						server = " (" + strings.TrimSpace(r.Status.ServerName+" "+r.Status.ServerVersion) + ")"
					}
					_, _ = fmt.Fprintf(w, "%s %s: connected in %s%s; %s\n", s.Green("✓"), label, r.Status.Latency.Round(time.Millisecond), server, toolCounts(r.Status))
				}
				return nil
			}); err != nil {
				return err
			}
			switch {
			case len(failed) == 1 && len(results) == 1:
				return errdefs.Quiet(failed[0])
			case len(failed) > 0:
				return errdefs.Newf(errdefs.KindUnavailable, "%d of %d MCP servers failed", len(failed), len(results))
			}
			return nil
		},
	}
}

// testMCPServers tests servers concurrently; each test is bounded by its
// server's timeout.
func testMCPServers(ctx context.Context, a *app.App, names []string, servers map[string]config.MCPServerConfig) []mcpTestResult {
	results := make([]mcpTestResult, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() {
			status, err := a.TestMCPServer(ctx, name)
			r := mcpTestResult{Server: name, OK: err == nil, Disabled: servers[name].Disabled, Status: status, err: err}
			if err != nil {
				r.Error, r.Hints = err.Error(), errdefs.Hints(err)
			}
			results[i] = r
		})
	}
	wg.Wait()
	return results
}

func toolCounts(s mcphub.Status) string {
	out := fmt.Sprintf("%d tools: %d read-only, %d need approval", s.Tools, s.ReadOnly, s.Allowed-s.ReadOnly)
	if blocked := s.Tools - s.Allowed; blocked > 0 {
		out += fmt.Sprintf(", %d not allowed", blocked)
	}
	return out
}

func newMCPServerToolsCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:   "tools NAME",
		Short: "List an external MCP server's tools and how the agent may use them",
		Long: `List an external MCP server's tools: whether the agent may use each one
(tools.allow and tools.deny), and whether it runs directly (read-only) or
only after a person approves it.`,
		Args: oneArg,
		RunE: func(cmd *cobra.Command, a []string) error {
			name := a[0]
			tools, err := st.app.MCPServerTools(cmd.Context(), name)
			if err != nil {
				return err
			}
			return st.printer.Print(tools, func(w io.Writer) error {
				if len(tools) == 0 {
					_, err := fmt.Fprintf(w, "MCP server %s offers no tools.\n", name)
					return err
				}
				_, _ = fmt.Fprintln(w, "TOOL\tACCESS\tALLOWED\tDESCRIPTION")
				for _, t := range tools {
					access := "approval"
					if t.ReadOnly {
						access = "read-only"
					}
					desc, _, _ := strings.Cut(strings.TrimSpace(t.Description), "\n")
					_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", t.Name, access, yesNo(t.Allowed), dash(truncate(desc, 70)))
				}
				_, err := fmt.Fprintf(w, "\nThe agent calls allowed tools as %s__<tool>; tools needing approval only file proposals ('hangar approve'), for labs only.\n", name)
				return err
			})
		},
	}
}

func newMCPServerLoginCmd(st *state) *cobra.Command {
	var envVar, header string
	var bearer bool
	cmd := &cobra.Command{
		Use:   "login NAME (--env VAR | --header NAME)",
		Short: "Store an external MCP server's credential in the OS keychain",
		Long: `Store a credential in the OS keychain (as mcp-NAME-KEY) and point the server's
environment variable (stdio servers) or header (HTTP servers) at it. The
value is read from the terminal without echo, or from standard input.

A header's value is sent as is: give the whole value, such as "Bearer TOKEN",
or just the token with --bearer.`,
		Example: `  hangar mcp server login github --env GITHUB_PERSONAL_ACCESS_TOKEN
  hangar mcp server login docs --header Authorization --bearer
  echo "$DOCS_TOKEN" | hangar mcp server login docs --header X-Api-Key`,
		Args: oneArg,
		RunE: func(cmd *cobra.Command, a []string) error {
			name, f := a[0], cmd.Flags()
			if f.Changed("env") == f.Changed("header") {
				return errdefs.WithHint(errdefs.New(errdefs.KindInvalidArgument, "give either --env or --header"),
					"stdio servers read credentials from environment variables (--env), HTTP servers from headers (--header)")
			}
			kind, key := app.MCPSecretEnv, envVar
			if f.Changed("header") {
				kind, key = app.MCPSecretHeader, header
			}
			if bearer && kind != app.MCPSecretHeader {
				return errdefs.New(errdefs.KindInvalidArgument, "--bearer goes with --header")
			}
			if strings.TrimSpace(key) == "" {
				return errdefs.Newf(errdefs.KindInvalidArgument, "--%s needs a name", kind)
			}
			s, ok := st.app.Config().MCP.Servers[name]
			switch {
			case !ok:
				return errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "MCP server %q is not configured", name), "add it first with 'hangar mcp server add'")
			case kind == app.MCPSecretEnv && s.URL != "":
				return errdefs.WithHint(errdefs.Newf(errdefs.KindInvalidArgument, "MCP server %s is an HTTP server: it takes credentials in headers", name), "use --header, e.g. --header Authorization --bearer")
			case kind == app.MCPSecretHeader && s.Command != "":
				return errdefs.WithHint(errdefs.Newf(errdefs.KindInvalidArgument, "MCP server %s is a stdio server: it takes credentials in environment variables", name), "use --env with the variable the server reads")
			}
			prompt := fmt.Sprintf("Value of %s for %s: ", key, name)
			if kind == app.MCPSecretHeader {
				prompt = fmt.Sprintf("Value of the %s header for %s: ", key, name)
				if bearer {
					prompt = fmt.Sprintf("Token for %s (sent as '%s: Bearer TOKEN'): ", name, key)
				}
			}
			secret, err := st.readMCPSecret(prompt, fmt.Sprintf("pipe it in: echo \"$TOKEN\" | hangar mcp server login %s --%s %s", name, kind, key))
			if err != nil {
				return err
			}
			if bearer {
				secret = "Bearer " + strings.TrimSpace(strings.TrimPrefix(secret, "Bearer "))
			}
			if err := st.app.MCPServerLogin(cmd.Context(), name, kind, key, secret); err != nil {
				return err
			}
			_, err = fmt.Fprintf(st.streams.Out, "Stored it in the keychain (keychain:%s). Check it with 'hangar mcp server test %s'.\n", app.MCPSecretEntry(name, key), name)
			return err
		},
	}
	f := cmd.Flags()
	f.StringVar(&envVar, "env", "", "environment variable the stdio server reads the credential from")
	f.StringVar(&header, "header", "", "header the HTTP server reads the credential from, such as Authorization")
	f.BoolVar(&bearer, "bearer", false, "read only the token and send 'Bearer TOKEN' in the header")
	return cmd
}

// readMCPSecret reads one line without echo from a terminal, or from
// standard input; pipeHint tells how to pipe it in.
func (st *state) readMCPSecret(prompt, pipeHint string) (string, error) {
	if f, ok := st.streams.In.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		_, _ = fmt.Fprint(st.streams.ErrOut, prompt)
		b, err := term.ReadPassword(int(f.Fd()))
		_, _ = fmt.Fprintln(st.streams.ErrOut)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(b)), nil
	}
	line, err := bufio.NewReader(st.streams.In).ReadString('\n')
	if strings.TrimSpace(line) == "" {
		if err == nil {
			err = errdefs.New(errdefs.KindInvalidArgument, "the secret is empty")
		} else {
			err = errdefs.New(errdefs.KindInvalidArgument, "no secret given on standard input")
		}
		return "", errdefs.WithHint(err, pipeHint)
	}
	return strings.TrimSpace(line), nil
}
