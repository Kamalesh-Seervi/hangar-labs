// Package openai implements llm.Provider for OpenAI-compatible chat APIs:
// OpenAI, a LiteLLM gateway (including GitHub Copilot models), Ollama,
// GitHub Models, vLLM and LM Studio.
//
// It speaks the chat-completions wire format directly over net/http. The
// official SDK is far larger than the two endpoints hangar uses (it added
// about 27 MiB to the binary), and these endpoints are a stable, widely
// implemented subset.
package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/llm"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/llm/llmhttp"
)

// DefaultBaseURL is OpenAI's API.
const DefaultBaseURL = "https://api.openai.com/v1"

// Options configure the provider.
type Options struct {
	Name    string
	BaseURL string // empty selects OpenAI
	APIKey  string
	Model   string
	// Local marks endpoints that keep data on this machine (Ollama).
	Local      bool
	HTTPClient *http.Client
	// MaxRetries retries rate limits, server errors and failed connections.
	MaxRetries int
}

// Provider talks to an OpenAI-compatible endpoint.
type Provider struct {
	o    Options
	base string
	c    *llmhttp.Client
	// official is true for api.openai.com, whose newer models require
	// max_completion_tokens; compatible servers expect max_tokens.
	official bool
}

var _ llm.Provider = (*Provider)(nil)

// New returns a provider.
func New(o Options) *Provider {
	base := llmhttp.TrimBase(o.BaseURL, "")
	if base == "" {
		base = DefaultBaseURL
	}
	hc := o.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 5 * time.Minute}
	}
	official := false
	if u, err := url.Parse(base); err == nil && u.Host == "api.openai.com" {
		official = true
	}
	key := o.APIKey
	c := &llmhttp.Client{Provider: o.Name, BaseURL: base, HTTP: hc, MaxRetries: o.MaxRetries}
	if key != "" {
		c.Header = func(_ context.Context, h http.Header) error {
			h.Set("Authorization", "Bearer "+key)
			return nil
		}
	}
	return &Provider{o: o, base: base, c: c, official: official}
}

func (p *Provider) Name() string  { return p.o.Name }
func (p *Provider) Model() string { return p.o.Model }
func (p *Provider) Local() bool   { return p.o.Local }

// Wire format of the chat-completions API.
type (
	chatRequest struct {
		Model               string          `json:"model"`
		Messages            []chatMessage   `json:"messages"`
		Tools               []chatTool      `json:"tools,omitempty"`
		ToolChoice          any             `json:"tool_choice,omitempty"`
		MaxTokens           int             `json:"max_tokens,omitempty"`
		MaxCompletionTokens int             `json:"max_completion_tokens,omitempty"`
		Temperature         *float64        `json:"temperature,omitempty"`
		ResponseFormat      *responseFormat `json:"response_format,omitempty"`
		Stream              bool            `json:"stream,omitempty"`
		StreamOptions       *streamOptions  `json:"stream_options,omitempty"`
	}
	chatMessage struct {
		Role       string     `json:"role"`
		Content    *string    `json:"content,omitempty"`
		ToolCalls  []toolCall `json:"tool_calls,omitempty"`
		ToolCallID string     `json:"tool_call_id,omitempty"`
	}
	toolCall struct {
		ID       string       `json:"id"`
		Type     string       `json:"type"`
		Function functionCall `json:"function"`
	}
	functionCall struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	}
	chatTool struct {
		Type     string      `json:"type"`
		Function functionDef `json:"function"`
	}
	functionDef struct {
		Name        string         `json:"name"`
		Description string         `json:"description,omitempty"`
		Parameters  map[string]any `json:"parameters"`
	}
	namedToolChoice struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	responseFormat struct {
		Type       string     `json:"type"`
		JSONSchema jsonSchema `json:"json_schema"`
	}
	jsonSchema struct {
		Name   string         `json:"name"`
		Schema map[string]any `json:"schema"`
		Strict bool           `json:"strict"`
	}
	streamOptions struct {
		IncludeUsage bool `json:"include_usage"`
	}
	usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	}
	chatResponse struct {
		Model   string `json:"model"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content   string     `json:"content"`
				ToolCalls []toolCall `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Usage *usage    `json:"usage"`
		Error *apiError `json:"error"`
	}
	streamChunk struct {
		Model   string `json:"model"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Delta        struct {
				Content   string `json:"content"`
				ToolCalls []struct {
					Index    int          `json:"index"`
					ID       string       `json:"id"`
					Function functionCall `json:"function"`
				} `json:"tool_calls"`
			} `json:"delta"`
		} `json:"choices"`
		Usage *usage    `json:"usage"`
		Error *apiError `json:"error"`
	}
	apiError struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	}
)

func str(s string) *string { return &s }

func (p *Provider) request(req llm.Request, stream bool) chatRequest {
	msgs := make([]chatMessage, 0, len(req.Messages)+1)
	if req.System != "" {
		msgs = append(msgs, chatMessage{Role: "system", Content: str(req.System)})
	}
	for i := range req.Messages {
		m := &req.Messages[i]
		switch m.Role {
		case llm.RoleUser:
			msgs = append(msgs, chatMessage{Role: "user", Content: str(m.Content)})
		case llm.RoleAssistant:
			cm := chatMessage{Role: "assistant"}
			if m.Content != "" || len(m.ToolCalls) == 0 {
				cm.Content = str(m.Content)
			}
			for _, c := range m.ToolCalls {
				cm.ToolCalls = append(cm.ToolCalls, toolCall{
					ID: c.ID, Type: "function",
					Function: functionCall{Name: c.Name, Arguments: string(llm.ArgumentsObject(c.Arguments))},
				})
			}
			msgs = append(msgs, cm)
		case llm.RoleTool:
			if r := m.ToolResult; r != nil {
				msgs = append(msgs, chatMessage{Role: "tool", Content: str(r.Content), ToolCallID: r.CallID})
			}
		}
	}
	cr := chatRequest{Model: p.o.Model, Messages: msgs, Temperature: req.Temperature, Stream: stream}
	for _, t := range req.Tools {
		cr.Tools = append(cr.Tools, chatTool{Type: "function", Function: functionDef{Name: t.Name, Description: t.Description, Parameters: t.Parameters}})
	}
	if len(cr.Tools) > 0 {
		switch req.ToolChoice {
		case "":
		case llm.ToolChoiceNone, llm.ToolChoiceRequired:
			cr.ToolChoice = req.ToolChoice
		default:
			var named namedToolChoice
			named.Type = "function"
			named.Function.Name = req.ToolChoice
			cr.ToolChoice = named
		}
	}
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = llm.DefaultMaxTokens
	}
	if p.official {
		cr.MaxCompletionTokens = maxTokens
	} else {
		cr.MaxTokens = maxTokens
	}
	if req.Schema != nil {
		cr.ResponseFormat = &responseFormat{Type: "json_schema", JSONSchema: jsonSchema{Name: req.Schema.Name, Schema: req.Schema.Schema, Strict: true}}
	}
	if stream {
		cr.StreamOptions = &streamOptions{IncludeUsage: true}
	}
	return cr
}

// Chat implements llm.Provider.
func (p *Provider) Chat(ctx context.Context, req llm.Request, onText llm.OnText) (*llm.Response, error) {
	stream := onText != nil
	resp, err := p.c.PostJSON(ctx, "/chat/completions", p.request(req, stream), stream)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if stream {
		return p.readStream(resp.Body, onText)
	}
	var cr chatResponse
	if err := p.c.Decode(resp, &cr); err != nil {
		return nil, err
	}
	if cr.Error != nil {
		return nil, llm.HTTPError(p.o.Name, 0, cr.Error.Message, nil)
	}
	out := &llm.Response{Model: cr.Model, StopReason: llm.StopOther}
	if cr.Usage != nil {
		out.Usage = llm.Usage{InputTokens: cr.Usage.PromptTokens, OutputTokens: cr.Usage.CompletionTokens}
	}
	if len(cr.Choices) > 0 {
		ch := &cr.Choices[0]
		out.Text = ch.Message.Content
		for _, c := range ch.Message.ToolCalls {
			if c.Function.Name != "" {
				out.ToolCalls = append(out.ToolCalls, llm.ToolCall{ID: c.ID, Name: c.Function.Name, Arguments: llm.ArgumentsObject(json.RawMessage(c.Function.Arguments))})
			}
		}
		out.StopReason = stopReason(ch.FinishReason)
	}
	return p.finish(out), nil
}

// readStream accumulates server-sent chunks: text deltas, tool calls whose
// arguments arrive in fragments, the finish reason and the usage that
// include_usage adds in a final chunk.
func (p *Provider) readStream(r io.Reader, onText llm.OnText) (*llm.Response, error) {
	type partial struct {
		id, name string
		args     strings.Builder
	}
	var (
		text   strings.Builder
		calls  []*partial
		finish string
		out    = &llm.Response{}
	)
	err := llmhttp.Events(r, func(_ string, data []byte) error {
		if string(data) == "[DONE]" {
			return llmhttp.ErrStop
		}
		var ch streamChunk
		if err := json.Unmarshal(data, &ch); err != nil {
			return p.c.Error(0, "", fmt.Errorf("decoding a stream chunk: %w", err))
		}
		if ch.Error != nil {
			return llm.HTTPError(p.o.Name, 0, ch.Error.Message, nil)
		}
		if ch.Model != "" {
			out.Model = ch.Model
		}
		if ch.Usage != nil {
			out.Usage = llm.Usage{InputTokens: ch.Usage.PromptTokens, OutputTokens: ch.Usage.CompletionTokens}
		}
		if len(ch.Choices) == 0 {
			return nil
		}
		c := &ch.Choices[0]
		if c.Delta.Content != "" {
			text.WriteString(c.Delta.Content)
			onText(c.Delta.Content)
		}
		for _, tc := range c.Delta.ToolCalls {
			if tc.Index < 0 || tc.Index > 255 {
				continue
			}
			for len(calls) <= tc.Index {
				calls = append(calls, &partial{})
			}
			pc := calls[tc.Index]
			if tc.ID != "" {
				pc.id = tc.ID
			}
			if tc.Function.Name != "" {
				pc.name = tc.Function.Name
			}
			pc.args.WriteString(tc.Function.Arguments)
		}
		if c.FinishReason != "" {
			finish = c.FinishReason
		}
		return nil
	})
	if err != nil {
		return nil, p.c.Error(0, "", err)
	}
	out.Text = text.String()
	for i, pc := range calls {
		if pc.name == "" {
			continue
		}
		id := pc.id
		if id == "" {
			id = "call_" + strconv.Itoa(i)
		}
		out.ToolCalls = append(out.ToolCalls, llm.ToolCall{ID: id, Name: pc.name, Arguments: llm.ArgumentsObject(json.RawMessage(pc.args.String()))})
	}
	out.StopReason = stopReason(finish)
	return p.finish(out), nil
}

func stopReason(finish string) llm.StopReason {
	switch finish {
	case "stop":
		return llm.StopEnd
	case "tool_calls", "function_call":
		return llm.StopToolUse
	case "length":
		return llm.StopMaxTokens
	default:
		return llm.StopOther
	}
}

func (p *Provider) finish(out *llm.Response) *llm.Response {
	if out.Model == "" {
		out.Model = p.o.Model
	}
	if len(out.ToolCalls) > 0 {
		out.StopReason = llm.StopToolUse
	}
	return out
}

// Models implements llm.Provider.
func (p *Provider) Models(ctx context.Context) ([]string, error) {
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := p.c.GetJSON(ctx, "/models", &list); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(list.Data))
	for _, m := range list.Data {
		out = append(out, m.ID)
	}
	return out, nil
}
