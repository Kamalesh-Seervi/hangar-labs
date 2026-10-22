// Package copilot implements llm.Provider and llm.Agentic on the GitHub
// Copilot CLI with the official Copilot SDK. Copilot runs the agent loop and
// calls back into hangar's tools, which are the only tools it is allowed to
// use: its built-in shell and file tools are disabled for hangar sessions.
package copilot

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"

	sdk "github.com/github/copilot-sdk/go"
	"github.com/github/copilot-sdk/go/rpc"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/llm"
)

// Options configure the provider.
type Options struct {
	Name  string
	Model string
	// CLIPath is the copilot binary; empty looks it up in PATH.
	CLIPath string
	Log     *slog.Logger
}

// Provider runs prompts through the Copilot CLI.
type Provider struct {
	o Options
}

var (
	_ llm.Provider = (*Provider)(nil)
	_ llm.Agentic  = (*Provider)(nil)
)

// New returns a provider; it fails if the Copilot CLI is not installed.
func New(o Options) (*Provider, error) {
	if o.CLIPath == "" {
		path, err := exec.LookPath("copilot")
		if err != nil {
			return nil, errdefs.WithHint(errdefs.New(errdefs.KindFailedPrecondition, "the GitHub Copilot CLI (copilot) is not installed"),
				"install it (brew install copilot-cli), then run 'copilot' once and sign in")
		}
		o.CLIPath = path
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	return &Provider{o: o}, nil
}

func (p *Provider) Name() string  { return p.o.Name }
func (p *Provider) Model() string { return p.o.Model }
func (p *Provider) Local() bool   { return false }

// start launches the CLI in headless mode and checks the sign-in.
func (p *Provider) start(ctx context.Context) (*sdk.Client, func(), error) {
	c := sdk.NewClient(&sdk.ClientOptions{
		Connection: sdk.StdioConnection{Path: p.o.CLIPath},
		LogLevel:   "error",
		Env:        os.Environ(),
	})
	if err := c.Start(ctx); err != nil {
		return nil, nil, errdefs.WithHint(errdefs.Wrap(errdefs.KindUnavailable, fmt.Errorf("starting the Copilot CLI: %w", err)),
			"check that 'copilot --version' works; update it with 'copilot update'")
	}
	stop := func() {
		if err := c.Stop(); err != nil {
			c.ForceStop()
		}
	}
	st, err := c.GetAuthStatus(ctx)
	if err != nil {
		stop()
		return nil, nil, errdefs.Wrap(errdefs.KindUnavailable, fmt.Errorf("checking Copilot sign-in: %w", err))
	}
	if !st.IsAuthenticated {
		stop()
		msg := "the Copilot CLI is not signed in"
		if st.StatusMessage != nil && *st.StatusMessage != "" {
			msg += ": " + *st.StatusMessage
		}
		return nil, nil, errdefs.WithHint(errdefs.New(errdefs.KindUnauthenticated, msg), "run 'copilot' and sign in with /login")
	}
	return c, stop, nil
}

// Models implements llm.Provider.
func (p *Provider) Models(ctx context.Context) ([]string, error) {
	c, stop, err := p.start(ctx)
	if err != nil {
		return nil, err
	}
	defer stop()
	models, err := c.ListModels(ctx)
	if err != nil {
		return nil, errdefs.Wrap(errdefs.KindUnavailable, err)
	}
	out := make([]string, 0, len(models))
	for i := range models {
		out = append(out, models[i].ID)
	}
	slices.Sort(out)
	return out, nil
}

// Chat implements llm.Provider. Copilot keeps the loop to itself, so tool
// calls made during a single Chat are recorded (and answered with a stub)
// rather than returned for hangar to run; agents use RunAgent instead.
func (p *Provider) Chat(ctx context.Context, req llm.Request, onText llm.OnText) (*llm.Response, error) {
	var mu sync.Mutex
	var calls []llm.ToolCall
	prompt := lastUserMessage(req.Messages)
	resp, err := p.RunAgent(ctx, llm.AgentRequest{
		System: req.System, Prompt: prompt, Tools: req.Tools, OnText: onText,
		Call: func(_ context.Context, id, name string, args json.RawMessage) (string, bool) {
			mu.Lock()
			calls = append(calls, llm.ToolCall{ID: id, Name: name, Arguments: args})
			mu.Unlock()
			return "recorded", false
		},
	})
	if err != nil {
		return nil, err
	}
	out := &llm.Response{Text: resp.Text, Usage: resp.Usage, Model: resp.Model, ToolCalls: calls, StopReason: llm.StopEnd}
	if len(calls) > 0 {
		out.StopReason = llm.StopToolUse
	}
	return out, nil
}

func lastUserMessage(msgs []llm.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == llm.RoleUser {
			return msgs[i].Content
		}
	}
	return ""
}

// RunAgent implements llm.Agentic.
func (p *Provider) RunAgent(ctx context.Context, req llm.AgentRequest) (*llm.AgentResponse, error) {
	c, stop, err := p.start(ctx)
	if err != nil {
		return nil, err
	}
	defer stop()

	tools := make([]sdk.Tool, 0, len(req.Tools))
	names := make([]string, 0, len(req.Tools))
	for _, t := range req.Tools {
		names = append(names, t.Name)
		tools = append(tools, sdk.Tool{
			Name: t.Name, Description: t.Description, Parameters: t.Parameters,
			// hangar enforces its own policy (read-only tools, approvals).
			SkipPermission: true,
			Handler: func(inv sdk.ToolInvocation) (sdk.ToolResult, error) {
				args, err := json.Marshal(inv.Arguments)
				if err != nil {
					args = []byte("{}")
				}
				out, isErr := req.Call(ctx, inv.ToolCallID, t.Name, args)
				result := "success"
				if isErr {
					result = "failure"
				}
				return sdk.ToolResult{TextResultForLLM: out, ResultType: result}, nil
			},
		})
	}
	// An empty working directory keeps Copilot from reading local files.
	wd, err := os.MkdirTemp("", "hangar-copilot-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(wd) }()
	streaming := req.OnText != nil
	no, yes := false, true
	reject := "hangar allows only its own tools in this session"
	sess, err := c.CreateSession(ctx, &sdk.SessionConfig{
		Model:          p.o.Model,
		SystemMessage:  &sdk.SystemMessageConfig{Mode: "replace", Content: req.System},
		Tools:          tools,
		AvailableTools: names,
		OnPermissionRequest: func(sdk.PermissionRequest, sdk.PermissionInvocation) (rpc.PermissionDecision, error) {
			return rpc.PermissionDecisionReject{Feedback: &reject}, nil
		},
		Streaming:              &streaming,
		WorkingDirectory:       wd,
		SkipCustomInstructions: &yes,
		EnableSkills:           &no,
		EnableConfigDiscovery:  &no,
	})
	if err != nil {
		return nil, p.classify(err)
	}
	defer func() { _ = sess.Disconnect() }()

	var mu sync.Mutex
	var usage llm.Usage
	model := p.o.Model
	unsubscribe := sess.On(func(ev sdk.SessionEvent) {
		switch d := ev.Data.(type) {
		case *rpc.AssistantMessageDeltaData:
			if req.OnText != nil && d.DeltaContent != "" {
				req.OnText(d.DeltaContent)
			}
		case *rpc.AssistantUsageData:
			mu.Lock()
			if d.InputTokens != nil {
				usage.InputTokens += int(*d.InputTokens)
			}
			if d.OutputTokens != nil {
				usage.OutputTokens += int(*d.OutputTokens)
			}
			if d.Model != "" {
				model = d.Model
			}
			mu.Unlock()
		}
	})
	defer unsubscribe()

	ev, err := sess.SendAndWait(ctx, sdk.MessageOptions{Prompt: req.Prompt})
	if err != nil {
		return nil, p.classify(err)
	}
	text := ""
	if ev != nil {
		if d, ok := ev.Data.(*rpc.AssistantMessageData); ok {
			text = d.Content
		}
	}
	mu.Lock()
	defer mu.Unlock()
	return &llm.AgentResponse{Text: text, Usage: usage, Model: model}, nil
}

func (p *Provider) classify(err error) error {
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "context deadline exceeded"):
		return errdefs.Wrap(errdefs.KindDeadlineExceeded, err)
	case strings.Contains(msg, "model") && (strings.Contains(msg, "not found") || strings.Contains(msg, "not available") || strings.Contains(msg, "unsupported")):
		return errdefs.WithHint(errdefs.Wrap(errdefs.KindNotFound, err), "list models with 'hangar ai models "+p.o.Name+"'")
	case strings.Contains(msg, "unauthorized") || strings.Contains(msg, "not authenticated"):
		return errdefs.WithHint(errdefs.Wrap(errdefs.KindUnauthenticated, err), "run 'copilot' and sign in with /login")
	}
	return errdefs.Wrap(errdefs.KindUnavailable, fmt.Errorf("%s: %w", p.o.Name, err))
}
