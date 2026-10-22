package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/app"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/llm"
)

func newAICmd(st *state) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ai",
		Short: "Configure AI providers for investigations and questions",
		Long: `Configure the language models hangar's AIOps agent uses.

Provider types:
  copilot             GitHub Copilot through the Copilot CLI (uses your Copilot
                      sign-in; no API key). Copilot runs the agent loop with
                      hangar's tools only; its shell and file tools are disabled.
  ollama              local models via the Ollama app (data stays on this machine)
  openai-compatible   OpenAI, a LiteLLM gateway, GitHub Models, vLLM, LM Studio:
                      anything speaking the OpenAI API
  anthropic           Claude models on Anthropic's API (prompt caching keeps
                      multi-step investigations cheap)
  gemini              Gemini models on the Gemini API (API key) or on Vertex AI
                      (--vertex-project; uses your gcloud ADC credentials)

API keys live in the OS keychain ('hangar ai login') or come from
environment variables (--key-ref env:VAR); they are never written to the
config file.`,
		GroupID: groupOps,
		Example: `  hangar ai add copilot --type copilot --model gpt-5-mini --default
  hangar ai add local --type ollama --model llama3.2
  hangar ai add claude --type anthropic --model claude-sonnet-4-5 --key-ref env:ANTHROPIC_API_KEY
  hangar ai add vertex --type gemini --model gemini-2.5-flash --vertex-project my-project
  hangar ai add gateway --type openai-compatible --base-url http://localhost:4000 --model github_copilot/gpt-5
  hangar ai login gateway
  hangar ai test`,
	}
	cmd.AddCommand(newAIListCmd(st), newAIAddCmd(st), newAILoginCmd(st), newAIRemoveCmd(st), newAIDefaultCmd(st),
		newAIModelsCmd(st), newAITestCmd(st))
	return cmd
}

type providerRow struct {
	Name    string               `json:"name"`
	Type    string               `json:"type"`
	Model   string               `json:"model"`
	BaseURL string               `json:"baseURL,omitempty"`
	Key     string               `json:"apiKeyRef,omitempty"`
	Vertex  *config.VertexConfig `json:"vertex,omitempty"`
	Default bool                 `json:"default"`
}

// endpoint describes where a provider sends prompts and how it signs in.
func (r providerRow) endpoint() (where, key string) {
	where, key = dash(r.BaseURL), dash(r.Key)
	switch {
	case r.Vertex != nil:
		where = "vertex:" + r.Vertex.Project + "/" + r.Vertex.Location
		key = "gcloud ADC"
	case r.Type == string(config.ProviderCopilot):
		key = "copilot sign-in"
	}
	return where, key
}

func newAIListCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls", "providers"},
		Short:   "List configured AI providers",
		Args:    cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			ai := st.app.Config().AI
			rows := make([]providerRow, 0, len(ai.Providers))
			for _, name := range sortedNames(ai.Providers) {
				p := ai.Providers[name]
				def := ai.Default == name || (ai.Default == "" && len(ai.Providers) == 1)
				rows = append(rows, providerRow{Name: name, Type: string(p.Type), Model: p.Model, BaseURL: p.BaseURL, Key: p.APIKeyRef, Vertex: p.Vertex, Default: def})
			}
			return st.printer.Print(rows, func(w io.Writer) error {
				if len(rows) == 0 {
					_, err := fmt.Fprintln(w, "No AI providers configured. Add one with 'hangar ai add' (see 'hangar ai --help').")
					return err
				}
				_, _ = fmt.Fprintln(w, "NAME\tTYPE\tMODEL\tENDPOINT\tKEY\tDEFAULT")
				for _, r := range rows {
					def := ""
					if r.Default {
						def = "*"
					}
					where, key := r.endpoint()
					_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", r.Name, r.Type, dash(r.Model), where, key, def)
				}
				return nil
			})
		},
	}
}

func newAIAddCmd(st *state) *cobra.Command {
	var typ, baseURL, model, keyRef, vertexProject, vertexLocation string
	var makeDefault, noVertex bool
	cmd := &cobra.Command{
		Use:   "add NAME",
		Short: "Add or update an AI provider",
		Args:  oneArg,
		RunE: func(_ *cobra.Command, args []string) error {
			name := args[0]
			if _, exists := st.app.Config().AI.Providers[name]; !exists && typ == "" {
				return errdefs.WithHint(errdefs.New(errdefs.KindInvalidArgument, "--type is required for a new provider"), "types: "+app.ProviderTypeList())
			}
			ch, err := st.app.SaveProvider(name, app.ProviderInput{
				Type: config.ProviderType(typ), BaseURL: baseURL, Model: model, KeyRef: keyRef,
				VertexProject: vertexProject, VertexLocation: vertexLocation, NoVertex: noVertex, MakeDefault: makeDefault,
			})
			if err != nil {
				return err
			}
			saved := ch.Provider
			verb := "Added"
			if !ch.Created {
				verb = "Updated"
			}
			_, _ = fmt.Fprintf(st.streams.Out, "%s AI provider %s (%s).\n", verb, name, saved.Type)
			switch {
			case saved.Model == "":
				_, _ = fmt.Fprintf(st.streams.Out, "Next: pick a model with 'hangar ai models %s', then 'hangar ai add %s --model NAME'.\n", name, name)
			case app.NeedsKey(saved) && saved.APIKeyRef == "":
				_, _ = fmt.Fprintf(st.streams.Out, "Next: store its API key with 'hangar ai login %s'.\n", name)
			case saved.Vertex != nil:
				_, _ = fmt.Fprintf(st.streams.Out, "Vertex AI uses your gcloud credentials ('gcloud auth application-default login'). Check it with 'hangar ai test %s'.\n", name)
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&typ, "type", "", "provider type: "+app.ProviderTypeList())
	f.StringVar(&baseURL, "base-url", "", "API base URL (default: the provider's public API, or the local Ollama app)")
	f.StringVar(&model, "model", "", "model name")
	f.StringVar(&keyRef, "key-ref", "", "API key reference: env:VAR or keychain:NAME")
	f.StringVar(&vertexProject, "vertex-project", "", "gemini: use Vertex AI in this Google Cloud project (gcloud ADC credentials, no API key)")
	f.StringVar(&vertexLocation, "vertex-location", "", "gemini: Vertex AI location (default us-central1; 'global' for the global endpoint)")
	f.BoolVar(&noVertex, "no-vertex", false, "gemini: switch back from Vertex AI to the Gemini API")
	f.BoolVar(&makeDefault, "default", false, "make this the default provider")
	cmd.MarkFlagsMutuallyExclusive("no-vertex", "vertex-project")
	cmd.MarkFlagsMutuallyExclusive("no-vertex", "vertex-location")
	return cmd
}

func newAILoginCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:   "login NAME",
		Short: "Store a provider's API key in the OS keychain",
		Long:  "Store a provider's API key in the OS keychain. The key is read from the terminal without echo, or from standard input.",
		Args:  oneArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if _, ok := st.app.Config().AI.Providers[name]; !ok {
				return errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "AI provider %q is not configured", name), "add it first with 'hangar ai add'")
			}
			key, err := st.readSecret("API key for "+name+": ", `echo "$KEY" | hangar ai login `+name)
			if err != nil {
				return err
			}
			if _, err := st.app.ProviderLogin(cmd.Context(), name, key); err != nil {
				return err
			}
			entry := app.ProviderKeyEntry(name)
			_, err = fmt.Fprintf(st.streams.Out, "Stored the key in the keychain (keychain:%s). Check it with 'hangar ai test %s'.\n", entry, name)
			return err
		},
	}
}

// readSecret reads one line without echo from a terminal, or from stdin;
// pipeExample shows how to pipe it in.
func (st *state) readSecret(prompt, pipeExample string) (string, error) {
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
	if err != nil && line == "" {
		return "", errdefs.WithHint(errdefs.New(errdefs.KindInvalidArgument, "nothing given on standard input"), "pipe it in: "+pipeExample)
	}
	key := strings.TrimSpace(line)
	if key == "" {
		return "", errdefs.New(errdefs.KindInvalidArgument, "the secret is empty")
	}
	return key, nil
}

func newAIRemoveCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:   "remove NAME",
		Short: "Remove an AI provider (and its keychain entry)",
		Args:  oneArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := st.app.RemoveProvider(cmd.Context(), name); err != nil {
				return err
			}
			_, err := fmt.Fprintf(st.streams.Out, "Removed AI provider %s.\n", name)
			return err
		},
	}
}

func newAIDefaultCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:   "default NAME",
		Short: "Set the default AI provider",
		Args:  oneArg,
		RunE: func(_ *cobra.Command, args []string) error {
			if err := st.app.SetDefaultProvider(args[0]); err != nil {
				return err
			}
			_, err := fmt.Fprintf(st.streams.Out, "Default AI provider: %s\n", args[0])
			return err
		},
	}
}

func (st *state) provider(ctx context.Context, name string, allowNoModel bool) (llm.Provider, error) {
	return st.app.Provider(ctx, name, allowNoModel)
}

func newAIModelsCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:   "models [NAME]",
		Short: "List the models a provider offers",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := st.provider(cmd.Context(), firstArg(args), true)
			if err != nil {
				return err
			}
			models, err := p.Models(cmd.Context())
			if err != nil {
				return err
			}
			slices.Sort(models)
			return st.printer.Print(models, func(w io.Writer) error {
				for _, m := range models {
					_, _ = fmt.Fprintln(w, m)
				}
				return nil
			})
		},
	}
}

func newAITestCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:   "test [NAME]",
		Short: "Send a small request to check a provider and its tool calling",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Minute)
			defer cancel()
			res, err := st.app.TestProvider(ctx, firstArg(args))
			if err != nil {
				return err
			}
			return st.printer.Print(res, func(w io.Writer) error {
				s := st.printer.Style
				_, _ = fmt.Fprintf(w, "%s %s answered in %s (model %s, %d+%d tokens)\n", s.Green("✓"), res.Provider, res.Latency, res.Model,
					res.Usage.InputTokens, res.Usage.OutputTokens)
				if res.ToolCall {
					_, _ = fmt.Fprintln(w, "  Tool calling works.")
				} else {
					_, _ = fmt.Fprintln(w, s.Yellow("  The model did not call the tool: investigations need a model with tool calling."))
				}
				where := "a cloud service"
				if res.Local {
					where = "this machine"
				}
				_, _ = fmt.Fprintf(w, "  Prompts go to %s.\n", where)
				return nil
			})
		},
	}
}

func firstArg(args []string) string {
	if len(args) > 0 {
		return args[0]
	}
	return ""
}

func sortedNames[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
