package openai

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/llm"
)

type capture struct {
	body map[string]any
	auth string
}

func server(t *testing.T, c *capture, handler func(w http.ResponseWriter, body map[string]any)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.auth = r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"llama3.2","object":"model"},{"id":"qwen3","object":"model"}]}`)
		case "/v1/chat/completions":
			raw, _ := io.ReadAll(r.Body)
			c.body = map[string]any{}
			_ = json.Unmarshal(raw, &c.body)
			handler(w, c.body)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

var conversation = llm.Request{
	System: "be brief",
	Messages: []llm.Message{
		{Role: llm.RoleUser, Content: "why is web down?"},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "c1", Name: "describe", Arguments: json.RawMessage(`{"name":"web"}`)}}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "c1", Name: "describe", Content: "CrashLoopBackOff"}},
	},
	Tools: []llm.Tool{{Name: "describe", Description: "describe an object", Parameters: map[string]any{"type": "object", "properties": map[string]any{}}}},
}

func TestChat(t *testing.T) {
	t.Parallel()
	var c capture
	srv := server(t, &c, func(w http.ResponseWriter, _ map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"x","object":"chat.completion","model":"llama3.2","choices":[{"index":0,"finish_reason":"tool_calls",
			"message":{"role":"assistant","content":"Checking logs.","tool_calls":[{"id":"c2","type":"function","function":{"name":"logs","arguments":"{\"pod\":\"web\"}"}}]}}],
			"usage":{"prompt_tokens":120,"completion_tokens":15,"total_tokens":135}}`)
	})
	p := New(Options{Name: "ollama", BaseURL: srv.URL + "/v1", Model: "llama3.2", Local: true})
	resp, err := p.Chat(t.Context(), conversation, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "Checking logs." || resp.StopReason != llm.StopToolUse || len(resp.ToolCalls) != 1 ||
		resp.ToolCalls[0].Name != "logs" || string(resp.ToolCalls[0].Arguments) != `{"pod":"web"}` || resp.Usage.InputTokens != 120 {
		t.Fatalf("response = %+v", resp)
	}
	msgs, _ := c.body["messages"].([]any)
	if len(msgs) != 4 {
		t.Fatalf("messages = %v", c.body["messages"])
	}
	roles := []string{}
	for _, m := range msgs {
		roles = append(roles, m.(map[string]any)["role"].(string))
	}
	if strings.Join(roles, ",") != "system,user,assistant,tool" {
		t.Fatalf("roles = %v", roles)
	}
	asst := msgs[2].(map[string]any)
	call := asst["tool_calls"].([]any)[0].(map[string]any)
	if call["id"] != "c1" || call["function"].(map[string]any)["arguments"] != `{"name":"web"}` {
		t.Fatalf("assistant tool call = %v", call)
	}
	if tool := msgs[3].(map[string]any); tool["tool_call_id"] != "c1" || tool["content"] != "CrashLoopBackOff" {
		t.Fatalf("tool message = %v", tool)
	}
	// Compatible servers get max_tokens; api.openai.com gets max_completion_tokens.
	if c.body["max_tokens"] == nil || c.body["max_completion_tokens"] != nil || c.body["model"] != "llama3.2" {
		t.Fatalf("token limit fields = %v", c.body)
	}
	tools := c.body["tools"].([]any)
	if fn := tools[0].(map[string]any)["function"].(map[string]any); fn["name"] != "describe" {
		t.Fatalf("tools = %v", tools)
	}
	if !p.Local() || p.Model() != "llama3.2" {
		t.Fatal("provider metadata")
	}
}

func TestStream(t *testing.T) {
	t.Parallel()
	var c capture
	srv := server(t, &c, func(w http.ResponseWriter, _ map[string]any) {
		w.Header().Set("Content-Type", "text/event-stream")
		chunks := []string{
			`{"id":"s","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"The pod "}}]}`,
			`{"id":"s","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"content":"crashes."}}]}`,
			`{"id":"s","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c9","type":"function","function":{"name":"events","arguments":"{\"names"}}]}}]}`,
			`{"id":"s","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"pace\":\"shop\"}"}}]},"finish_reason":"tool_calls"}]}`,
			`{"id":"s","object":"chat.completion.chunk","model":"m","choices":[],"usage":{"prompt_tokens":50,"completion_tokens":7,"total_tokens":57}}`,
		}
		for _, ch := range chunks {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", ch)
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})
	p := New(Options{Name: "litellm", BaseURL: srv.URL + "/v1", APIKey: "sk-test", Model: "github_copilot/gpt-5"})
	var text strings.Builder
	resp, err := p.Chat(t.Context(), conversation, func(d string) { text.WriteString(d) })
	if err != nil {
		t.Fatal(err)
	}
	if text.String() != "The pod crashes." || resp.Text != "The pod crashes." || len(resp.ToolCalls) != 1 ||
		string(resp.ToolCalls[0].Arguments) != `{"namespace":"shop"}` || resp.Usage.OutputTokens != 7 {
		t.Fatalf("stream = %q %+v", text.String(), resp)
	}
	if c.auth != "Bearer sk-test" || c.body["stream"] != true {
		t.Fatalf("auth = %q, stream = %v", c.auth, c.body["stream"])
	}
	if so, _ := c.body["stream_options"].(map[string]any); so["include_usage"] != true {
		t.Fatalf("stream_options = %v", c.body["stream_options"])
	}
}

func TestErrorsAndModels(t *testing.T) {
	t.Parallel()
	var c capture
	srv := server(t, &c, func(w http.ResponseWriter, _ map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"message":"Incorrect API key provided","type":"invalid_request_error","code":"invalid_api_key"}}`)
	})
	p := New(Options{Name: "openai", BaseURL: srv.URL + "/v1", APIKey: "bad", Model: "gpt-x"})
	_, err := p.Chat(t.Context(), llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}}}, nil)
	if !errdefs.Is(err, errdefs.KindUnauthenticated) || !strings.Contains(err.Error(), "Incorrect API key") || len(errdefs.Hints(err)) == 0 {
		t.Fatalf("err = %v", err)
	}
	models, err := p.Models(t.Context())
	if err != nil || strings.Join(models, ",") != "llama3.2,qwen3" {
		t.Fatalf("models = %v, %v", models, err)
	}
	dead := New(Options{Name: "down", BaseURL: "http://127.0.0.1:1/v1", Model: "m"})
	if _, err := dead.Chat(t.Context(), llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}}}, nil); !errdefs.Is(err, errdefs.KindUnavailable) {
		t.Fatalf("unreachable = %v", err)
	}
}

func TestRetriesTransientFailures(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"message":"slow down"}}`)
		case 2:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, "upstream unavailable")
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"model":"m","choices":[{"finish_reason":"stop","message":{"content":"ok"}}]}`)
		}
	}))
	t.Cleanup(srv.Close)
	p := New(Options{Name: "flaky", BaseURL: srv.URL, Model: "m", MaxRetries: 2})
	resp, err := p.Chat(t.Context(), llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}}}, nil)
	if err != nil || resp.Text != "ok" || calls.Load() != 3 {
		t.Fatalf("resp = %+v, err = %v, calls = %d", resp, err, calls.Load())
	}

	// Without retries left, the last failure is reported with its message.
	calls.Store(1)
	_, err = New(Options{Name: "flaky", BaseURL: srv.URL, Model: "m"}).Chat(t.Context(), llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}}}, nil)
	if !errdefs.Is(err, errdefs.KindUnavailable) || !strings.Contains(err.Error(), "upstream unavailable") {
		t.Fatalf("503 = %v", err)
	}
}

func TestErrorShapes(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]string{
		`{"error":"model 'nope' not found"}`:        "model 'nope' not found",
		`{"error":{"message":"model is required"}}`: "model is required",
		`<html>bad gateway config</html>`:           "bad gateway config",
		``:                                          "Not Found",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, body)
		}))
		_, err := New(Options{Name: "x", BaseURL: srv.URL, Model: "m"}).Models(t.Context())
		srv.Close()
		if !errdefs.IsNotFound(err) || !strings.Contains(err.Error(), want) {
			t.Errorf("body %q: err = %v", body, err)
		}
	}
}

func TestStreamEdgeCases(t *testing.T) {
	t.Parallel()
	var c capture
	srv := server(t, &c, func(w http.ResponseWriter, body map[string]any) {
		w.Header().Set("Content-Type", "text/event-stream")
		if body["model"] == "broken" {
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"par\"}}]}\n\ndata: {\"error\":{\"message\":\"context window exceeded\"}}\n\n")
			return
		}
		// Comments, no space after "data:", and tool calls without IDs.
		_, _ = io.WriteString(w, ": keep-alive\n\ndata:{\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"name\":\"events\",\"arguments\":\"\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
	})
	resp, err := New(Options{Name: "x", BaseURL: srv.URL + "/v1", Model: "m"}).Chat(t.Context(), conversation, func(string) {})
	if err != nil || len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "call_0" || string(resp.ToolCalls[0].Arguments) != "{}" || resp.StopReason != llm.StopToolUse {
		t.Fatalf("resp = %+v, %v", resp, err)
	}
	if c.auth != "" {
		t.Fatalf("no key must mean no Authorization header, got %q", c.auth)
	}
	_, err = New(Options{Name: "x", BaseURL: srv.URL + "/v1", Model: "broken"}).Chat(t.Context(), conversation, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "context window exceeded") {
		t.Fatalf("error in stream = %v", err)
	}
}

func TestOfficialAPIUsesMaxCompletionTokens(t *testing.T) {
	t.Parallel()
	p := New(Options{Name: "openai", Model: "gpt-x"})
	req := p.request(llm.Request{MaxTokens: 100, Schema: &llm.Schema{Name: "r", Schema: map[string]any{"type": "object"}}}, false)
	if p.base != DefaultBaseURL || req.MaxCompletionTokens != 100 || req.MaxTokens != 0 || req.ResponseFormat == nil || !req.ResponseFormat.JSONSchema.Strict {
		t.Fatalf("request = %+v", req)
	}
}

func TestToolChoice(t *testing.T) {
	t.Parallel()
	p := New(Options{Name: "x", BaseURL: "http://localhost:4000", Model: "m"})
	for choice, want := range map[string]string{
		"":                     "null",
		llm.ToolChoiceNone:     `"none"`,
		llm.ToolChoiceRequired: `"required"`,
		"describe":             `{"type":"function","function":{"name":"describe"}}`,
	} {
		req := conversation
		req.ToolChoice = choice
		got, _ := json.Marshal(p.request(req, false).ToolChoice)
		if string(got) != want {
			t.Errorf("tool choice %q = %s, want %s", choice, got, want)
		}
	}
	// Without tools, tool_choice is invalid on OpenAI and must be omitted.
	if got := p.request(llm.Request{ToolChoice: llm.ToolChoiceNone}, false).ToolChoice; got != nil {
		t.Fatalf("tool choice without tools = %v", got)
	}
}
