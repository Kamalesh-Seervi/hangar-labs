// Package llmtest provides a scripted llm.Provider for tests and
// reproducible demos.
package llmtest

import (
	"context"
	"encoding/json"
	"strings"
	"sync"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/llm"
)

// Step is one scripted reply: a fixed response, an error, or a function of
// the request.
type Step struct {
	Response *llm.Response
	Err      error
	Func     func(llm.Request) (*llm.Response, error)
}

// Fake replays Steps in order and records every request.
type Fake struct {
	ProviderName string
	ModelName    string
	IsLocal      bool
	ModelList    []string

	mu       sync.Mutex
	steps    []Step
	requests []llm.Request
}

var _ llm.Provider = (*Fake)(nil)

// New returns a fake that replies with steps in order.
func New(steps ...Step) *Fake {
	return &Fake{ProviderName: "fake", ModelName: "fake-model", steps: steps}
}

// Then appends steps.
func (f *Fake) Then(steps ...Step) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.steps = append(f.steps, steps...)
	return f
}

// Requests returns the requests received so far.
func (f *Fake) Requests() []llm.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]llm.Request(nil), f.requests...)
}

func (f *Fake) Name() string  { return f.ProviderName }
func (f *Fake) Model() string { return f.ModelName }
func (f *Fake) Local() bool   { return f.IsLocal }

// Models implements llm.Provider.
func (f *Fake) Models(context.Context) ([]string, error) {
	if f.ModelList == nil {
		return []string{f.ModelName}, nil
	}
	return f.ModelList, nil
}

// Chat implements llm.Provider.
func (f *Fake) Chat(ctx context.Context, req llm.Request, onText llm.OnText) (*llm.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.requests = append(f.requests, req)
	if len(f.steps) == 0 {
		f.mu.Unlock()
		return nil, errdefs.New(errdefs.KindInternal, "llmtest: no scripted response left")
	}
	step := f.steps[0]
	f.steps = f.steps[1:]
	f.mu.Unlock()

	resp, err := step.Response, step.Err
	if step.Func != nil {
		resp, err = step.Func(req)
	}
	if err != nil {
		return nil, err
	}
	out := *resp
	if out.Model == "" {
		out.Model = f.ModelName
	}
	if out.StopReason == "" {
		out.StopReason = llm.StopEnd
		if len(out.ToolCalls) > 0 {
			out.StopReason = llm.StopToolUse
		}
	}
	if onText != nil && out.Text != "" {
		for _, word := range strings.SplitAfter(out.Text, " ") {
			onText(word)
		}
	}
	return &out, nil
}

// Text is a step replying with text.
func Text(s string) Step {
	return Step{Response: &llm.Response{Text: s, Usage: llm.Usage{InputTokens: 100, OutputTokens: len(strings.Fields(s))}}}
}

// Call is a step requesting one tool call with arguments marshaled from args.
func Call(id, name string, args any) Step {
	raw, err := json.Marshal(args)
	if err != nil {
		panic(err)
	}
	return Step{Response: &llm.Response{
		ToolCalls: []llm.ToolCall{{ID: id, Name: name, Arguments: raw}},
		Usage:     llm.Usage{InputTokens: 100, OutputTokens: 20},
	}}
}

// Calls is a step requesting several tool calls at once.
func Calls(calls ...llm.ToolCall) Step {
	return Step{Response: &llm.Response{ToolCalls: calls, Usage: llm.Usage{InputTokens: 100, OutputTokens: 20 * len(calls)}}}
}

// Fail is a step returning err.
func Fail(err error) Step { return Step{Err: err} }
