package app

import (
	"context"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/config"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/llm"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/notify"
)

// ProviderTest is the outcome of a provider check.
type ProviderTest struct {
	Provider string    `json:"provider"`
	Model    string    `json:"model"`
	Local    bool      `json:"local"`
	Reply    string    `json:"reply"`
	Latency  string    `json:"latency"`
	Usage    llm.Usage `json:"usage"`
	ToolCall bool      `json:"toolCalling"`
}

// TestProvider sends a provider (the default when name is empty) a small
// request that invites a tool call: investigations need tool calling.
func (a *App) TestProvider(ctx context.Context, name string) (*ProviderTest, error) {
	p, err := a.Provider(ctx, name, false)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	tool := llm.Tool{
		Name: "report_status", Description: "Report that the connection works.",
		Parameters: map[string]any{"type": "object", "properties": map[string]any{"ok": map[string]any{"type": "boolean"}}, "required": []string{"ok"}},
	}
	resp, err := p.Chat(ctx, llm.Request{
		System:    "You are a connectivity check. Call report_status with ok=true.",
		Messages:  []llm.Message{{Role: llm.RoleUser, Content: "Check the connection."}},
		Tools:     []llm.Tool{tool},
		MaxTokens: 200,
	}, nil)
	if err != nil {
		return nil, err
	}
	return &ProviderTest{
		Provider: p.Name(), Model: resp.Model, Local: p.Local(), Reply: strings.TrimSpace(resp.Text),
		Latency: time.Since(start).Round(time.Millisecond).String(), Usage: resp.Usage, ToolCall: len(resp.ToolCalls) > 0,
	}, nil
}

// TestEvent is the notification `hangar notify test` sends.
func TestEvent() notify.Event {
	return notify.Event{
		Kind: config.EventOpened, Target: LabTargetPrefix + "demo", TargetName: "demo", Severity: "critical",
		Title: "Test notification from hangar", Text: "If you can read this, the channel works.", Command: "hangar problems", At: time.Now(),
	}
}

// TestChannel sends the test notification to one channel, ignoring its
// filters.
func (a *App) TestChannel(ctx context.Context, name string) error {
	if _, ok := a.Config().Notify.Channels[name]; !ok {
		return errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "notification channel %q is not configured", name), "add it with 'hangar notify add'")
	}
	n, resolveErr := a.Notifier(ctx)
	for i := range n.Channels {
		if n.Channels[i].Name == name {
			return n.Send(ctx, n.Channels[i], TestEvent())
		}
	}
	return errdefs.WithHint(errdefs.Wrap(errdefs.KindFailedPrecondition, resolveErr), "store the webhook URL with 'hangar notify login "+name+"'")
}
