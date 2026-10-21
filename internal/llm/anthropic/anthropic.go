// Package anthropic implements llm.Provider for Anthropic's Messages API.
//
// Like package openai it speaks the wire format over net/http: hangar uses
// two endpoints, and the SDK would add megabytes to the binary. Requests
// mark the tools, the system prompt and the conversation so far for prompt
// caching, so the steps of an investigation re-read their shared prefix
// from the cache instead of paying for it again.
package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/llm"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/llm/llmhttp"
)

// DefaultBaseURL is Anthropic's API.
const DefaultBaseURL = "https://api.anthropic.com"

const (
	apiVersion = "2023-06-01"
	// schemaTool is the forced tool that carries structured output.
	schemaTool = "respond"
	maxPages   = 20
)

// Options configure the provider.
type Options struct {
	Name string
	// BaseURL selects a gateway; empty selects Anthropic. A trailing /v1 is
	// accepted.
	BaseURL    string
	APIKey     string
	Model      string
	HTTPClient *http.Client
	// MaxRetries retries rate limits, overload, server errors and failed
	// connections.
	MaxRetries int
}

// Provider talks to the Messages API.
type Provider struct {
	o Options
	c *llmhttp.Client
}

var _ llm.Provider = (*Provider)(nil)

// New returns a provider.
func New(o Options) *Provider {
	base := llmhttp.TrimBase(o.BaseURL, "/v1")
	if base == "" {
		base = DefaultBaseURL
	}
	hc := o.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 5 * time.Minute}
	}
	key := o.APIKey
	return &Provider{o: o, c: &llmhttp.Client{
		Provider: o.Name, BaseURL: base + "/v1", HTTP: hc, MaxRetries: o.MaxRetries,
		Header: func(_ context.Context, h http.Header) error {
			h.Set("anthropic-version", apiVersion)
			if key != "" {
				h.Set("x-api-key", key)
			}
			return nil
		},
	}}
}

func (p *Provider) Name() string  { return p.o.Name }
func (p *Provider) Model() string { return p.o.Model }
func (p *Provider) Local() bool   { return false }

// Wire format of the Messages API.
type (
	request struct {
		Model       string      `json:"model"`
		MaxTokens   int         `json:"max_tokens"`
		System      []block     `json:"system,omitempty"`
		Messages    []message   `json:"messages"`
		Tools       []tool      `json:"tools,omitempty"`
		ToolChoice  *toolChoice `json:"tool_choice,omitempty"`
		Temperature *float64    `json:"temperature,omitempty"`
		Stream      bool        `json:"stream,omitempty"`
	}
	message struct {
		Role    string  `json:"role"`
		Content []block `json:"content"`
	}
	// block is a content block: text, tool_use or tool_result.
	block struct {
		Type         string          `json:"type"`
		Text         string          `json:"text,omitempty"`
		ID           string          `json:"id,omitempty"`
		Name         string          `json:"name,omitempty"`
		Input        json.RawMessage `json:"input,omitempty"`
		ToolUseID    string          `json:"tool_use_id,omitempty"`
		Content      string          `json:"content,omitempty"`
		IsError      bool            `json:"is_error,omitempty"`
		CacheControl *cacheControl   `json:"cache_control,omitempty"`
	}
	cacheControl struct {
		Type string `json:"type"`
	}
	tool struct {
		Name         string         `json:"name"`
		Description  string         `json:"description,omitempty"`
		InputSchema  map[string]any `json:"input_schema"`
		CacheControl *cacheControl  `json:"cache_control,omitempty"`
	}
	toolChoice struct {
		Type string `json:"type"`
		Name string `json:"name,omitempty"`
	}
	usage struct {
		InputTokens              int `json:"input_tokens"`
		OutputTokens             int `json:"output_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	}
	response struct {
		Model      string  `json:"model"`
		Content    []block `json:"content"`
		StopReason string  `json:"stop_reason"`
		Usage      usage   `json:"usage"`
	}
	apiError struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	}
	event struct {
		Type         string    `json:"type"`
		Message      *response `json:"message"`
		Index        int       `json:"index"`
		ContentBlock *block    `json:"content_block"`
		Delta        struct {
			Type        string `json:"type"`
			Text        string `json:"text"`
			PartialJSON string `json:"partial_json"`
			StopReason  string `json:"stop_reason"`
		} `json:"delta"`
		Usage *usage    `json:"usage"`
		Error *apiError `json:"error"`
	}
)

var ephemeral = &cacheControl{Type: "ephemeral"}

// total counts every input token: uncached, written to and read from the
// cache, matching what other providers report as prompt tokens.
func (u usage) total() llm.Usage {
	return llm.Usage{InputTokens: u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens, OutputTokens: u.OutputTokens}
}

func (p *Provider) request(req llm.Request, stream bool) request {
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = llm.DefaultMaxTokens
	}
	r := request{Model: p.o.Model, MaxTokens: maxTokens, Temperature: req.Temperature, Stream: stream}
	if req.System != "" {
		r.System = []block{{Type: "text", Text: req.System, CacheControl: ephemeral}}
	}
	tools := req.Tools
	choice := req.ToolChoice
	if req.Schema != nil {
		tools = append(slices.Clip(tools), llm.Tool{Name: schemaTool, Description: "Respond with the requested JSON object.", Parameters: req.Schema.Schema})
		choice = schemaTool
	}
	for _, t := range tools {
		r.Tools = append(r.Tools, tool{Name: t.Name, Description: t.Description, InputSchema: inputSchema(t.Parameters)})
	}
	if n := len(r.Tools); n > 0 {
		r.Tools[n-1].CacheControl = ephemeral
		switch choice {
		case "":
		case llm.ToolChoiceNone:
			r.ToolChoice = &toolChoice{Type: "none"}
		case llm.ToolChoiceRequired:
			r.ToolChoice = &toolChoice{Type: "any"}
		default:
			r.ToolChoice = &toolChoice{Type: "tool", Name: choice}
		}
	}
	r.Messages = messages(llm.FlattenTools(req.Messages, len(r.Tools)))
	if n := len(r.Messages); n > 0 {
		last := r.Messages[n-1].Content
		last[len(last)-1].CacheControl = ephemeral
	}
	return r
}

// inputSchema returns a tool's parameters, which must be an object schema.
func inputSchema(params map[string]any) map[string]any {
	if len(params) == 0 {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	return params
}

// messages converts a conversation. Consecutive turns of one role merge
// into one message (tool results follow the assistant's tool use as user
// content, before any text), and empty text is dropped because the API
// rejects empty blocks.
func messages(msgs []llm.Message) []message {
	out := make([]message, 0, len(msgs))
	add := func(role string, blocks ...block) {
		if len(blocks) == 0 {
			return
		}
		if n := len(out); n > 0 && out[n-1].Role == role {
			out[n-1].Content = append(out[n-1].Content, blocks...)
			return
		}
		out = append(out, message{Role: role, Content: blocks})
	}
	for i := range msgs {
		m := &msgs[i]
		switch m.Role {
		case llm.RoleUser:
			if strings.TrimSpace(m.Content) != "" {
				add("user", block{Type: "text", Text: m.Content})
			}
		case llm.RoleAssistant:
			var blocks []block
			if strings.TrimSpace(m.Content) != "" {
				blocks = append(blocks, block{Type: "text", Text: strings.TrimRight(m.Content, " \t\r\n")})
			}
			for _, c := range m.ToolCalls {
				blocks = append(blocks, block{Type: "tool_use", ID: c.ID, Name: c.Name, Input: llm.ValidObject(c.Arguments)})
			}
			add("assistant", blocks...)
		case llm.RoleTool:
			if r := m.ToolResult; r != nil {
				add("user", block{Type: "tool_result", ToolUseID: r.CallID, Content: r.Content, IsError: r.IsError})
			}
		}
	}
	return out
}

// Chat implements llm.Provider.
func (p *Provider) Chat(ctx context.Context, req llm.Request, onText llm.OnText) (*llm.Response, error) {
	stream := onText != nil
	body := p.request(req, stream)
	if len(body.Messages) == 0 {
		return nil, p.c.Error(400, "the conversation is empty", nil)
	}
	resp, err := p.c.PostJSON(ctx, "/messages", body, stream)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if stream {
		return p.readStream(resp.Body, onText, req.Schema != nil)
	}
	var r response
	if err := p.c.Decode(resp, &r); err != nil {
		return nil, err
	}
	return p.finish(&r, req.Schema != nil), nil
}

// finish converts a complete message.
func (p *Provider) finish(r *response, schema bool) *llm.Response {
	out := &llm.Response{Model: r.Model, Usage: r.Usage.total(), StopReason: stopReason(r.StopReason)}
	if out.Model == "" {
		out.Model = p.o.Model
	}
	var text strings.Builder
	for i := range r.Content {
		b := &r.Content[i]
		switch b.Type {
		case "text":
			text.WriteString(b.Text)
		case "tool_use":
			input := llm.ValidObject(b.Input)
			if schema && b.Name == schemaTool {
				text.Reset()
				text.Write(input)
				out.StopReason = llm.StopEnd
				continue
			}
			out.ToolCalls = append(out.ToolCalls, llm.ToolCall{ID: b.ID, Name: b.Name, Arguments: input})
		}
	}
	out.Text = text.String()
	if len(out.ToolCalls) > 0 {
		out.StopReason = llm.StopToolUse
	}
	return out
}

// readStream assembles a streamed message: content blocks arrive as a
// start event, deltas (text, or tool input as JSON fragments) and a stop.
func (p *Provider) readStream(rd io.Reader, onText llm.OnText, schema bool) (*llm.Response, error) {
	type partial struct {
		block
		text, json strings.Builder
	}
	var (
		r       response
		parts   []*partial
		stopped bool
	)
	err := llmhttp.Events(rd, func(_ string, data []byte) error {
		var ev event
		if err := json.Unmarshal(data, &ev); err != nil {
			return p.c.Error(0, "", fmt.Errorf("decoding a stream event: %w", err))
		}
		switch ev.Type {
		case "message_start":
			if ev.Message != nil {
				r.Model, r.Usage = ev.Message.Model, ev.Message.Usage
			}
		case "content_block_start":
			if ev.ContentBlock == nil || ev.Index < 0 || ev.Index > 1023 {
				return nil
			}
			for len(parts) <= ev.Index {
				parts = append(parts, nil)
			}
			parts[ev.Index] = &partial{block: block{Type: ev.ContentBlock.Type, ID: ev.ContentBlock.ID, Name: ev.ContentBlock.Name}}
			parts[ev.Index].text.WriteString(ev.ContentBlock.Text)
		case "content_block_delta":
			if ev.Index < 0 || ev.Index >= len(parts) || parts[ev.Index] == nil {
				return nil
			}
			pt := parts[ev.Index]
			switch ev.Delta.Type {
			case "text_delta":
				pt.text.WriteString(ev.Delta.Text)
				if ev.Delta.Text != "" {
					onText(ev.Delta.Text)
				}
			case "input_json_delta":
				pt.json.WriteString(ev.Delta.PartialJSON)
			}
		case "message_delta":
			if ev.Delta.StopReason != "" {
				r.StopReason = ev.Delta.StopReason
			}
			if u := ev.Usage; u != nil {
				r.Usage.OutputTokens = u.OutputTokens
				if u.InputTokens > 0 {
					r.Usage.InputTokens = u.InputTokens
				}
				if u.CacheCreationInputTokens > 0 {
					r.Usage.CacheCreationInputTokens = u.CacheCreationInputTokens
				}
				if u.CacheReadInputTokens > 0 {
					r.Usage.CacheReadInputTokens = u.CacheReadInputTokens
				}
			}
		case "message_stop":
			stopped = true
			return llmhttp.ErrStop
		case "error":
			if ev.Error != nil {
				return p.c.Error(statusOf(ev.Error.Type), ev.Error.Message, nil)
			}
			return p.c.Error(500, "the stream reported an error", nil)
		}
		return nil
	})
	if err != nil {
		return nil, p.c.Error(0, "", err)
	}
	if !stopped {
		return nil, p.c.Error(0, "", errors.New("the response stream ended early"))
	}
	for _, pt := range parts {
		if pt == nil {
			continue
		}
		b := pt.block
		switch b.Type {
		case "text":
			b.Text = pt.text.String()
		case "tool_use":
			b.Input = json.RawMessage(pt.json.String())
		}
		r.Content = append(r.Content, b)
	}
	return p.finish(&r, schema), nil
}

// statusOf maps the error types of stream errors to HTTP statuses.
func statusOf(typ string) int {
	switch typ {
	case "invalid_request_error":
		return http.StatusBadRequest
	case "authentication_error":
		return http.StatusUnauthorized
	case "permission_error":
		return http.StatusForbidden
	case "not_found_error":
		return http.StatusNotFound
	case "request_too_large":
		return http.StatusRequestEntityTooLarge
	case "rate_limit_error":
		return http.StatusTooManyRequests
	case "overloaded_error":
		return 529
	default:
		return http.StatusInternalServerError
	}
}

func stopReason(s string) llm.StopReason {
	switch s {
	case "end_turn", "stop_sequence":
		return llm.StopEnd
	case "tool_use":
		return llm.StopToolUse
	case "max_tokens", "model_context_window_exceeded":
		return llm.StopMaxTokens
	default:
		return llm.StopOther
	}
}

// Models implements llm.Provider.
func (p *Provider) Models(ctx context.Context) ([]string, error) {
	var out []string
	after := ""
	for range maxPages {
		path := "/models?limit=1000"
		if after != "" {
			path += "&after_id=" + url.QueryEscape(after)
		}
		var page struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
			HasMore bool   `json:"has_more"`
			LastID  string `json:"last_id"`
		}
		if err := p.c.GetJSON(ctx, path, &page); err != nil {
			return nil, err
		}
		for _, m := range page.Data {
			out = append(out, m.ID)
		}
		if !page.HasMore || page.LastID == "" || page.LastID == after {
			break
		}
		after = page.LastID
	}
	return out, nil
}
