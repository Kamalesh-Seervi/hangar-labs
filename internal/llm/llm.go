// Package llm is hangar's model-provider abstraction: chat with native tool
// calling, optional streaming, structured output and usage accounting.
// Implementations live in subpackages (openai-compatible APIs including
// LiteLLM and Ollama, Anthropic, Gemini on the Gemini API or Vertex AI, the
// GitHub Copilot CLI) plus a scripted fake for tests; package providers
// builds them from configuration.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

// Role is the author of a message.
type Role string

// Roles. System prompts go in Request.System, not in messages.
const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// Message is one conversation turn: user text, an assistant reply (text
// and/or tool calls), or the result of one tool call.
type Message struct {
	Role       Role        `json:"role"`
	Content    string      `json:"content,omitempty"`
	ToolCalls  []ToolCall  `json:"toolCalls,omitempty"`
	ToolResult *ToolResult `json:"toolResult,omitempty"`
}

// ToolCall is a model's request to run a tool.
type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	// Signature is opaque provider state that must be sent back with the
	// call in later turns (Gemini's thought signatures).
	Signature string `json:"signature,omitempty"`
}

// ToolResult answers one ToolCall.
type ToolResult struct {
	CallID  string `json:"callId"`
	Name    string `json:"name"`
	Content string `json:"content"`
	IsError bool   `json:"isError,omitempty"`
}

// Tool describes a function the model may call. Parameters is a JSON Schema
// of type object.
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// Schema requests structured output: a JSON object matching Schema.
type Schema struct {
	Name   string
	Schema map[string]any
}

// Request is one model call.
type Request struct {
	System   string
	Messages []Message
	Tools    []Tool
	// ToolChoice constrains tool use: "" lets the model decide, ToolChoiceNone
	// and ToolChoiceRequired forbid or require a call, and a tool's name
	// requires that tool. Servers that do not support it ignore it.
	ToolChoice  string
	MaxTokens   int // 0 selects DefaultMaxTokens
	Temperature *float64
	Schema      *Schema
}

// Tool choices other than a tool's name.
const (
	ToolChoiceNone     = "none"
	ToolChoiceRequired = "required"
)

// DefaultMaxTokens bounds replies when a request does not.
const DefaultMaxTokens = 4096

// StopReason says why a model stopped.
type StopReason string

// Stop reasons, normalized across providers.
const (
	StopEnd       StopReason = "end"
	StopToolUse   StopReason = "tool_use"
	StopMaxTokens StopReason = "max_tokens"
	StopOther     StopReason = "other"
)

// Usage counts tokens.
type Usage struct {
	InputTokens  int `json:"inputTokens"`
	OutputTokens int `json:"outputTokens"`
}

// Add accumulates u2 into u.
func (u *Usage) Add(u2 Usage) {
	u.InputTokens += u2.InputTokens
	u.OutputTokens += u2.OutputTokens
}

// Response is a model reply.
type Response struct {
	Text       string     `json:"text"`
	ToolCalls  []ToolCall `json:"toolCalls,omitempty"`
	StopReason StopReason `json:"stopReason"`
	Usage      Usage      `json:"usage"`
	Model      string     `json:"model"`
}

// Message returns the reply as an assistant message for the next turn.
func (r *Response) Message() Message {
	return Message{Role: RoleAssistant, Content: r.Text, ToolCalls: r.ToolCalls}
}

// OnText receives streamed text as it arrives.
type OnText func(delta string)

// Provider is a configured model endpoint.
type Provider interface {
	// Name is the configured provider name.
	Name() string
	// Model is the model requests use.
	Model() string
	// Local reports whether prompts stay on this machine (data policies).
	Local() bool
	// Chat sends a request. With onText set, text is streamed to it as it
	// arrives; the complete response is returned either way.
	Chat(ctx context.Context, req Request, onText OnText) (*Response, error)
	// Models lists the models the endpoint offers.
	Models(ctx context.Context) ([]string, error)
}

// Allowed reports whether data from a target with the given policy may be
// sent to p. Lab data (an empty policy) may go anywhere.
func Allowed(policy config.DataPolicy, p Provider) error {
	if policy == config.DataPolicyLocalOnly && !p.Local() {
		return errdefs.WithHint(errdefs.Newf(errdefs.KindPermissionDenied,
			"this target's data policy is local-only, but provider %q sends data to a cloud service", p.Name()),
			"use a local provider such as Ollama, or change the target's dataPolicy")
	}
	return nil
}

// Redacts reports whether a policy requires pseudonymizing identifiers
// (emails, IPs) on top of secret redaction, which always applies.
func Redacts(policy config.DataPolicy) bool { return policy == config.DataPolicyRedactedCloud }

// HTTPError converts a provider API failure into an errdefs error with a
// hint for the user. status is the HTTP status (0 if unknown).
func HTTPError(provider string, status int, msg string, err error) error {
	return HTTPErrorHint(provider, status, msg, err, "")
}

// HTTPErrorHint is HTTPError for providers that do not authenticate with an
// API key: authHint replaces the 'hangar ai login' hint on 401 responses.
func HTTPErrorHint(provider string, status int, msg string, err error, authHint string) error {
	if authHint == "" {
		authHint = "check the API key: hangar ai login " + provider
	}
	if msg == "" && err != nil {
		msg = err.Error()
	}
	msg = strings.TrimSpace(msg)
	if len(msg) > 300 {
		msg = msg[:300] + "…"
	}
	wrapped := fmt.Errorf("%s: %s", provider, msg)
	switch {
	case status == http.StatusUnauthorized:
		return errdefs.WithHint(errdefs.Wrap(errdefs.KindUnauthenticated, wrapped), authHint)
	case status == http.StatusForbidden:
		return errdefs.WithHint(errdefs.Wrap(errdefs.KindPermissionDenied, wrapped), "the key lacks access to this model or API")
	case status == http.StatusNotFound:
		return errdefs.WithHint(errdefs.Wrap(errdefs.KindNotFound, wrapped), "check the model name: hangar ai models "+provider)
	case status == http.StatusTooManyRequests:
		return errdefs.WithHint(errdefs.Wrap(errdefs.KindUnavailable, wrapped), "rate limited or out of quota; retry later")
	case status == http.StatusRequestEntityTooLarge:
		return errdefs.WithHint(errdefs.Wrap(errdefs.KindInvalidArgument, wrapped), "the request is too large for this model; ask a narrower question")
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		return errdefs.Wrap(errdefs.KindInvalidArgument, wrapped)
	case status >= 500:
		return errdefs.Wrap(errdefs.KindUnavailable, wrapped)
	case errors.Is(err, context.DeadlineExceeded):
		return errdefs.Wrap(errdefs.KindDeadlineExceeded, wrapped)
	case errors.Is(err, context.Canceled):
		return errdefs.Wrap(errdefs.KindCanceled, wrapped)
	case status == 0:
		return errdefs.WithHint(errdefs.Wrap(errdefs.KindUnavailable, wrapped), "is the endpoint reachable? hangar ai test "+provider)
	default:
		return errdefs.Wrap(errdefs.KindUnknown, wrapped)
	}
}

// ArgumentsObject returns tool-call arguments as a JSON object, tolerating
// the empty string some providers send for parameterless calls.
func ArgumentsObject(raw json.RawMessage) json.RawMessage {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return json.RawMessage("{}")
	}
	return raw
}

// ValidObject returns raw if it is a JSON object, else {}. APIs that embed
// arguments as JSON (not as a string) need it: a call cut off by the token
// limit must not make the next request unencodable.
func ValidObject(raw json.RawMessage) json.RawMessage {
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "{") && json.Valid([]byte(trimmed)) {
		return json.RawMessage(trimmed)
	}
	return json.RawMessage("{}")
}

// FlattenTools rewrites the tool calls and results in msgs as plain text
// when a request declares no tools (APIs such as Anthropic's reject tool
// blocks then); otherwise it returns msgs unchanged.
func FlattenTools(msgs []Message, tools int) []Message {
	if tools > 0 || !slices.ContainsFunc(msgs, func(m Message) bool { return len(m.ToolCalls) > 0 || m.ToolResult != nil }) {
		return msgs
	}
	out := make([]Message, 0, len(msgs))
	for _, m := range msgs {
		switch {
		case len(m.ToolCalls) > 0:
			var b strings.Builder
			b.WriteString(m.Content)
			for _, c := range m.ToolCalls {
				if b.Len() > 0 {
					b.WriteByte('\n')
				}
				fmt.Fprintf(&b, "[called %s (call %s) with %s]", c.Name, c.ID, ArgumentsObject(c.Arguments))
			}
			out = append(out, Message{Role: RoleAssistant, Content: b.String()})
		case m.ToolResult != nil:
			r := m.ToolResult
			label := "result"
			if r.IsError {
				label = "error"
			}
			out = append(out, Message{Role: RoleUser, Content: fmt.Sprintf("[%s of %s (call %s)]\n%s", label, r.Name, r.CallID, r.Content)})
		default:
			out = append(out, m)
		}
	}
	return out
}

// Agentic providers run the tool-calling loop themselves (GitHub Copilot
// through its CLI): hangar supplies the tools and executes every call
// through Call, so the same redaction, audit and approval rules apply.
type Agentic interface {
	Provider
	RunAgent(ctx context.Context, req AgentRequest) (*AgentResponse, error)
}

// AgentRequest is one agentic run.
type AgentRequest struct {
	System string
	Prompt string
	Tools  []Tool
	// Call executes a tool for the provider.
	Call   func(ctx context.Context, id, name string, args json.RawMessage) (output string, isError bool)
	OnText OnText
}

// AgentResponse is the final answer of an agentic run.
type AgentResponse struct {
	Text  string
	Usage Usage
	Model string
}
