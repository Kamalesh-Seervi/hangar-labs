package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/app"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

func newGitCmd(st *state) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "git",
		Short: "Connect GitHub or GitHub Enterprise Server for GitOps labs and the AI agent",
		Long: `A lab can read its GitOps repositories from GitHub instead of running Gitea:

  spec:
    profiles: [gitops]
    git:
      provider: github                # Gitea is not installed
      url: https://github.example.com # GitHub Enterprise Server; omit for github.com
      repos: [acme/platform-config]

'hangar up' registers the repositories in Argo CD with the host's token.
The AI agent uses the same token to see what changed in a GitOps
repository, and to propose fixes as pull requests that you approve.

The token comes from 'hangar git login' (kept in the OS keychain), from an
environment variable (--env), or, without either, from your GitHub CLI login
(gh auth token). A fine-grained token needs Contents read on the
repositories; opening pull requests also needs Contents and Pull requests
write.`,
		GroupID: groupOps,
		Example: `  hangar git login                     # github.com; paste a token
  hangar git login github.example.com --env GHE_TOKEN
  hangar git test --repo acme/platform-config
  hangar git test --lab shop           # the repositories of lab shop`,
	}
	cmd.AddCommand(newGitListCmd(st), newGitLoginCmd(st), newGitTestCmd(st), newGitRemoveCmd(st))
	return cmd
}

func newGitListCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List GitHub hosts and where their tokens come from",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			hosts := st.app.GitHosts(cmd.Context())
			return st.printer.Print(hosts, func(w io.Writer) error {
				_, _ = fmt.Fprintln(w, "HOST\tTOKEN\tLABS")
				for _, h := range hosts {
					_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", h.Host, tokenSource(h), dash(strings.Join(h.Labs, ",")))
				}
				return nil
			})
		},
	}
}

// tokenSource describes where a host's token comes from.
func tokenSource(h app.GitHostView) string {
	s := map[string]string{
		app.GitTokenKeychain: "keychain",
		app.GitTokenEnv:      strings.TrimPrefix(h.TokenRef, "env:") + " (environment)",
		app.GitTokenGH:       "GitHub CLI (gh auth token)",
		app.GitTokenNone:     "none: public repositories only",
	}[h.Source]
	if h.Error != "" {
		s += " (unreadable)"
	}
	return s
}

func newGitLoginCmd(st *state) *cobra.Command {
	var env string
	cmd := &cobra.Command{
		Use:   "login [HOST]",
		Short: "Store a GitHub token in the OS keychain",
		Long: `Store an access token for a GitHub host (github.com by default, or a GitHub
Enterprise Server) in the OS keychain. The token is read from the terminal
without echo, or from standard input. With --env, hangar reads it from an
environment variable instead and stores nothing.`,
		Example: `  hangar git login
  gh auth token | hangar git login
  hangar git login github.example.com --env GHE_TOKEN`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			host, err := app.NormalizeGitHost(firstArg(args))
			if err != nil {
				return err
			}
			if env != "" {
				if err := st.app.SetGitTokenRef(host, "env:"+env); err != nil {
					return err
				}
				_, err := fmt.Fprintf(st.streams.Out, "hangar reads the %s token from $%s. Check it with 'hangar git test %s'.\n", host, env, host)
				return err
			}
			token, err := st.readSecret("Token for "+host+": ", "gh auth token --hostname "+host+" | hangar git login "+host)
			if err != nil {
				return err
			}
			ref, err := st.app.GitLogin(cmd.Context(), host, token)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(st.streams.Out, "Stored the %s token in the keychain (%s). Check it with 'hangar git test %s'; run 'hangar up' so labs pick it up.\n", host, ref, host)
			return err
		},
	}
	cmd.Flags().StringVar(&env, "env", "", "read the token from this environment variable instead of the keychain")
	return cmd
}

func newGitTestCmd(st *state) *cobra.Command {
	var repos []string
	cmd := &cobra.Command{
		Use:   "test [HOST]",
		Short: "Check a GitHub token and its access to repositories",
		Long: `Sign in to a GitHub host and check what the token may do with repositories:
read them (Argo CD, the agent) and push to them (pull requests). With --lab
the repositories come from the lab's blueprint.`,
		Example: `  hangar git test
  hangar git test --repo acme/platform-config --repo acme/apps
  hangar git test --lab shop`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			host := firstArg(args)
			if len(repos) == 0 && st.flags.lab != "" {
				labHost, labRepos, err := st.app.LabGitRepos(ctx, st.flags.lab)
				if err != nil {
					return err
				}
				host, repos = cmpOr(host, labHost), labRepos
			}
			res, err := st.app.TestGitHost(ctx, host, repos)
			if err != nil {
				return err
			}
			var failed int
			for _, r := range res.Repos {
				if !r.Read {
					failed++
				}
			}
			err = st.printer.Print(res, func(w io.Writer) error {
				s := st.printer.Style
				who := "anonymous: public repositories only, 60 API requests an hour"
				if res.Login != "" {
					who = fmt.Sprintf("signed in as %s (%s), %d of %d API requests left this hour", res.Login, tokenSource(app.GitHostView{Source: res.Source}), res.RateRemaining, res.RateLimit)
				}
				_, _ = fmt.Fprintf(w, "%s %s: %s\n", s.Green("✓"), res.Host, who)
				for _, r := range res.Repos {
					switch {
					case r.Error != "":
						_, _ = fmt.Fprintf(w, "  %s %s: %s\n", s.Red("✗"), r.Repo, r.Error)
					case r.Write:
						_, _ = fmt.Fprintf(w, "  %s %s: read and write (pull requests), default branch %s\n", s.Green("✓"), r.Repo, r.DefaultBranch)
					default:
						_, _ = fmt.Fprintf(w, "  %s %s: read only (the agent cannot open pull requests), default branch %s\n", s.Yellow("!"), r.Repo, r.DefaultBranch)
					}
				}
				return nil
			})
			if err == nil && failed > 0 {
				err = errdefs.Quiet(errdefs.Newf(errdefs.KindPermissionDenied, "%d of %d repositories cannot be read", failed, len(res.Repos)))
			}
			return err
		},
	}
	cmd.Flags().StringArrayVar(&repos, "repo", nil, "repository to check, owner/name or a URL (repeatable)")
	return cmd
}

func newGitRemoveCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:     "remove HOST",
		Aliases: []string{"rm"},
		Short:   "Forget a GitHub host and delete its token from the keychain",
		Args:    oneArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := st.app.RemoveGitHost(cmd.Context(), args[0]); err != nil {
				return err
			}
			_, err := fmt.Fprintf(st.streams.Out, "Removed %s. Labs that read from it fall back to your GitHub CLI login, or public access, at the next 'hangar up'.\n", args[0])
			return err
		},
	}
}
