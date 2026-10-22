package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/agent"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/aiops"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/app"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/daemon"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/llm"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/mcpserver"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/redact"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/version"
)

func newMCPCmd(st *state) *cobra.Command {
	var target string
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Serve hangar's AIOps tools to MCP clients over stdio",
		Long: `Serve hangar's tools, problems, runbooks and investigation prompts over the
Model Context Protocol (stdio), for VS Code Copilot, Claude, Cursor or the
Copilot CLI. Configure a client with 'hangar mcp config --client NAME'.

MCP clients follow the same rules as hangar's own agent: output is redacted
and audited, attached clusters are read-only, and lab changes wait for
'hangar approve'. Targets with a local-only data policy are not served,
because MCP clients usually send data to cloud models.`,
		GroupID: groupOps,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			t, err := st.aiTarget(ctx, target)
			if err != nil {
				return err
			}
			if t.Policy == config.DataPolicyLocalOnly {
				return errdefs.WithHint(errdefs.Newf(errdefs.KindPermissionDenied,
					"%s has a local-only data policy; MCP clients usually send data to cloud models", t.ID),
					"allow it with 'hangar attach "+t.Name+" --context ... --data-policy redacted-cloud'")
			}
			ps, as, err := st.app.AIOpsStores(ctx)
			if err != nil {
				return err
			}
			env := &agent.Env{
				Target: t.ID, Lab: t.Lab, Clients: t.Clients, Audit: as, Actor: "mcp",
				Redactor: &redact.Redactor{Pseudonymize: llm.Redacts(t.Policy)}, Git: st.app,
			}
			if t.Lab {
				env.Approvals = as.Approver("")
			}
			srv := mcpserver.New(mcpserver.Options{
				Env: env, Registry: agent.NewRegistry(t.Lab), Version: version.Get().Version,
				Problems: func(ctx context.Context) ([]aiops.Problem, error) {
					if _, _, err := st.app.Scan(ctx, t); err != nil {
						return nil, err
					}
					return ps.List(ctx, aiops.ListOptions{Target: t.ID, Active: true})
				},
			})
			st.app.Log.Info("serving MCP over stdio", "target", t.ID)
			if err := srv.Run(ctx, &mcp.StdioTransport{}); err != nil && ctx.Err() == nil {
				return err
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&target, "target", "", "attached cluster to serve instead of the lab")
	cmd.AddCommand(newMCPConfigCmd(st), newMCPServerCmd(st))
	return cmd
}

func newMCPConfigCmd(st *state) *cobra.Command {
	var client, target, name string
	var write bool
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Show (or write) the MCP configuration for a client",
		Example: `  hangar mcp config --client vscode            # print the snippet and where it goes
  hangar mcp config --client claude --write    # merge it into Claude's config`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !slices.Contains(app.MCPClientNames, client) {
				return errdefs.WithHint(errdefs.Newf(errdefs.KindInvalidArgument, "unknown client %q", client), "use vscode, claude, cursor or copilot")
			}
			command, err := daemon.Executable(exec.LookPath)
			if err != nil {
				command = "hangar"
			}
			args := []string{"mcp"}
			if target != "" {
				args = append(args, "--target", target)
			} else {
				// Pin the lab: clients start the server in their own working
				// directory, where this lab's hangar.yaml is not found.
				switch lab, err := st.labName(cmd.Context()); {
				case err == nil:
					args = append(args, "--lab", lab)
				case errdefs.IsNotFound(err):
					// No lab yet; the server will use the first one created.
				default:
					return err
				}
			}
			env := map[string]string{}
			if h := st.getenv("HANGAR_HOME"); h != "" {
				env["HANGAR_HOME"] = h
			}
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			c, err := app.NewMCPClientConfig(client, name, home, command, args, env)
			if err != nil {
				return err
			}
			if !write {
				_, _ = fmt.Fprintf(st.streams.Out, "Add this to %s:\n\n%s\n\nOr run again with --write to merge it for you.\n", c.File, c.Snippet())
				return nil
			}
			if err := c.Write(); err != nil {
				return err
			}
			_, err = fmt.Fprintf(st.streams.Out, "%s Wrote the %q MCP server to %s (backup: %s.bak). Restart %s to load it.\n",
				st.printer.Style.Green("✓"), name, c.File, c.File, client)
			return err
		},
	}
	cmd.Flags().StringVar(&client, "client", "vscode", "vscode, claude, cursor or copilot")
	cmd.Flags().StringVar(&target, "target", "", "serve an attached cluster instead of the lab")
	cmd.Flags().StringVar(&name, "name", "hangar", "server name in the client's configuration")
	cmd.Flags().BoolVar(&write, "write", false, "merge the entry into the client's configuration file")
	return cmd
}
