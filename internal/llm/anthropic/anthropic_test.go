package anthropic

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/llm"
)

// conversation is an agent run mid-way: two parallel tool calls answered,
// then a nudge from hangar.
var conversation = llm.Request{
	System: "be brief",
	Messages: []llm.Message{
		{Role: llm.RoleUser, Content: "why is web down?"},
		{Role: llm.RoleAssistant, Content: "Checking.  ", ToolCalls: []llm.ToolCall{
			{ID: "toolu_1", Name: "describe", Arguments: json.RawMessage(`{"name":"web"}`)},
			{ID: "toolu_2", Name: "logs", Arguments: json.RawMessage(`{"pod":"web-`)}, // cut off by max_tokens
		}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "toolu_1", Name: "describe", Content: "CrashLoopBackOff"}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "toolu_2", Name: "logs", Content: "invalid arguments", IsError: true}},
		{Role: llm.RoleAssistant}, // empty turns are dropped
		{Role: llm.RoleUser, Content: "Call submit_report now."},
	},
	Tools: []llm.Tool{
		{Name: "describe", Description: "describe an object", Parameters: map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}}}},
		{Name: "list", Description: "list problems"},
	},
	ToolChoice: "describe",
}

func TestRequest(t *testing.T) {
	t.Parallel()
	p := New(Options{Name: "claude", Model: "claude-x"})
	raw, err := json.Marshal(p.request(conversation, true))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	_ = json.Unmarshal(raw, &got)
	want := `{"max_tokens":4096,"messages":[` +
		`{"content":[{"text":"why is web down?","type":"text"}],"role":"user"},` +
		`{"content":[{"text":"Checking.","type":"text"},{"id":"toolu_1","input":{"name":"web"},"name":"describe","type":"tool_use"},{"id":"toolu_2","input":{},"name":"logs","type":"tool_use"}],"role":"assistant"},` +
		`{"content":[{"content":"CrashLoopBackOff","tool_use_id":"toolu_1","type":"tool_result"},{"content":"invalid arguments","is_error":true,"tool_use_id":"toolu_2","type":"tool_result"},{"cache_control":{"type":"ephemeral"},"text":"Call submit_report now.","type":"text"}],"role":"user"}],` +
		`"model":"claude-x","stream":true,` +
		`"system":[{"cache_control":{"type":"ephemeral"},"text":"be brief","type":"text"}],` +
		`"tool_choice":{"name":"describe","type":"tool"},` +
		`"tools":[{"description":"describe an object","input_schema":{"properties":{"name":{"type":"string"}},"type":"object"},"name":"describe"},` +
		`{"cache_control":{"type":"ephemeral"},"description":"list problems","input_schema":{"properties":{},"type":"object"},"name":"list"}]}`
	var wantMap map[string]any
	if err := json.Unmarshal([]byte(want), &wantMap); err != nil {
		t.Fatal(err)
	}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(wantMap)
	if !bytes.Equal(gotJSON, wantJSON) {
		t.Fatalf("request:\n got %s\nwant %s", gotJSON, wantJSON)
	}

	for choice, want := range map[string]string{llm.ToolChoiceNone: `{"type":"none"}`, llm.ToolChoiceRequired: `{"type":"any"}`, "": "null"} {
		req := conversation
		req.ToolChoice = choice
		b, _ := json.Marshal(p.request(req, false).ToolChoice)
		if string(b) != want {
			t.Errorf("tool choice %q = %s, want %s", choice, b, want)
		}
	}
}

func TestRequestWithoutToolsFlattensHistory(t *testing.T) {
	t.Parallel()
	req := conversation
	req.Tools, req.ToolChoice = nil, ""
	r := New(Options{Model: "m"}).request(req, false)
	raw, _ := json.Marshal(r)
	if strings.Contains(string(raw), "tool_use") || strings.Contains(string(raw), "tool_result") || r.ToolChoice != nil {
		t.Fatalf("tool blocks without tools: %s", raw)
	}
	if !strings.Contains(string(raw), "[called describe (call toolu_1)") || !strings.Contains(string(raw), "[error of logs (call toolu_2)]") {
		t.Fatalf("flattened history lost information: %s", raw)
	}
	for i := 1; i < len(r.Messages); i++ {
		if r.Messages[i].Role == r.Messages[i-1].Role {
			t.Fatalf("roles must alternate: %s", raw)
		}
	}
}

type captured struct {
	path, key, version string
	body               map[string]any
}

func server(t *testing.T, c *captured, reply func(w http.ResponseWriter, body map[string]any)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.path, c.key, c.version = r.URL.RequestURI(), r.Header.Get("x-api-key"), r.Header.Get("anthropic-version")
		raw, _ := io.ReadAll(r.Body)
		c.body = map[string]any{}
		_ = json.Unmarshal(raw, &c.body)
		reply(w, c.body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestChat(t *testing.T) {
	t.Parallel()
	var c captured
	srv := server(t, &c, func(w http.ResponseWriter, _ map[string]any) {
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-x-20250101",
			"content":[{"type":"text","text":"Looking at logs."},{"type":"tool_use","id":"toolu_9","name":"logs","input":{"pod":"web"}}],
			"stop_reason":"tool_use","usage":{"input_tokens":10,"cache_creation_input_tokens":200,"cache_read_input_tokens":1000,"output_tokens":30}}`)
	})
	p := New(Options{Name: "claude", BaseURL: srv.URL + "/v1/", APIKey: "sk-ant-test", Model: "claude-x"})
	resp, err := p.Chat(t.Context(), conversation, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.path != "/v1/messages" || c.key != "sk-ant-test" || c.version != apiVersion || c.body["stream"] != nil {
		t.Fatalf("request: path %q key %q version %q stream %v", c.path, c.key, c.version, c.body["stream"])
	}
	if resp.Text != "Looking at logs." || len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "toolu_9" || string(resp.ToolCalls[0].Arguments) != `{"pod":"web"}` ||
		resp.StopReason != llm.StopToolUse || resp.Model != "claude-x-20250101" || resp.Usage != (llm.Usage{InputTokens: 1210, OutputTokens: 30}) {
		t.Fatalf("response = %+v", resp)
	}
	if p.Local() || p.Name() != "claude" || p.Model() != "claude-x" {
		t.Fatal("identity")
	}
}

func TestStream(t *testing.T) {
	t.Parallel()
	var c captured
	srv := server(t, &c, func(w http.ResponseWriter, _ map[string]any) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, strings.Join([]string{
			`event: message_start`,
			`data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[],"stop_reason":null,"usage":{"input_tokens":25,"cache_read_input_tokens":100,"output_tokens":1}}}`,
			``,
			`event: content_block_start`,
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			``,
			`event: ping`,
			`data: {"type": "ping"}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Let me "}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"check."}}`,
			``,
			`event: content_block_stop`,
			`data: {"type":"content_block_stop","index":0}`,
			``,
			`event: content_block_start`,
			`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_7","name":"logs","input":{}}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":""}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"pod\": \"we"}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"b\"}"}}`,
			``,
			`event: content_block_stop`,
			`data: {"type":"content_block_stop","index":1}`,
			``,
			`event: content_block_start`,
			`data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_8","name":"list","input":{}}}`,
			``,
			`event: content_block_stop`,
			`data: {"type":"content_block_stop","index":2}`,
			``,
			`event: message_delta`,
			`data: {"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":42}}`,
			``,
			`event: message_stop`,
			`data: {"type":"message_stop"}`,
			``,
		}, "\n"))
	})
	var streamed strings.Builder
	resp, err := New(Options{Name: "claude", BaseURL: srv.URL, APIKey: "k", Model: "claude-x"}).Chat(t.Context(), conversation, func(d string) { streamed.WriteString(d) })
	if err != nil {
		t.Fatal(err)
	}
	if c.body["stream"] != true || streamed.String() != "Let me check." || resp.Text != "Let me check." {
		t.Fatalf("streamed %q, text %q, stream flag %v", streamed.String(), resp.Text, c.body["stream"])
	}
	if len(resp.ToolCalls) != 2 || string(resp.ToolCalls[0].Arguments) != `{"pod": "web"}` || string(resp.ToolCalls[1].Arguments) != `{}` ||
		resp.StopReason != llm.StopToolUse || resp.Usage != (llm.Usage{InputTokens: 125, OutputTokens: 42}) {
		t.Fatalf("response = %+v", resp)
	}
}

func TestStreamFailures(t *testing.T) {
	t.Parallel()
	var c captured
	srv := server(t, &c, func(w http.ResponseWriter, body map[string]any) {
		w.Header().Set("Content-Type", "text/event-stream")
		switch body["model"] {
		case "overloaded":
			_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"m\",\"usage\":{}}}\n\nevent: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n")
		default:
			_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"m\",\"usage\":{}}}\n\n")
		}
	})
	_, err := New(Options{BaseURL: srv.URL, APIKey: "k", Model: "overloaded"}).Chat(t.Context(), conversation, func(string) {})
	if !errdefs.Is(err, errdefs.KindUnavailable) || !strings.Contains(err.Error(), "Overloaded") {
		t.Fatalf("overloaded = %v", err)
	}
	_, err = New(Options{BaseURL: srv.URL, APIKey: "k", Model: "cut"}).Chat(t.Context(), conversation, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "ended early") {
		t.Fatalf("truncated stream = %v", err)
	}
}

func TestStructuredOutput(t *testing.T) {
	t.Parallel()
	var c captured
	srv := server(t, &c, func(w http.ResponseWriter, _ map[string]any) {
		_, _ = io.WriteString(w, `{"model":"m","content":[{"type":"tool_use","id":"toolu_1","name":"respond","input":{"verdict":"oom"}}],"stop_reason":"tool_use","usage":{}}`)
	})
	resp, err := New(Options{BaseURL: srv.URL, APIKey: "k", Model: "m"}).Chat(t.Context(), llm.Request{
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "classify"}},
		Schema:   &llm.Schema{Name: "verdict", Schema: map[string]any{"type": "object", "properties": map[string]any{"verdict": map[string]any{"type": "string"}}}},
	}, nil)
	if err != nil || resp.Text != `{"verdict":"oom"}` || len(resp.ToolCalls) != 0 || resp.StopReason != llm.StopEnd {
		t.Fatalf("structured = %+v, %v", resp, err)
	}
	if choice, _ := c.body["tool_choice"].(map[string]any); choice["name"] != schemaTool {
		t.Fatalf("tool_choice = %v", c.body["tool_choice"])
	}
}

func TestModelsAndErrors(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("x-api-key") != "good":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`)
		case r.URL.Query().Get("after_id") == "":
			_, _ = io.WriteString(w, `{"data":[{"id":"claude-a"},{"id":"claude-b"}],"has_more":true,"last_id":"claude-b"}`)
		default:
			_, _ = io.WriteString(w, `{"data":[{"id":"claude-c"}],"has_more":false,"last_id":"claude-c"}`)
		}
	}))
	t.Cleanup(srv.Close)
	models, err := New(Options{Name: "claude", BaseURL: srv.URL, APIKey: "good"}).Models(t.Context())
	if err != nil || strings.Join(models, ",") != "claude-a,claude-b,claude-c" {
		t.Fatalf("models = %v, %v", models, err)
	}
	_, err = New(Options{Name: "claude", BaseURL: srv.URL, APIKey: "bad"}).Models(t.Context())
	if !errdefs.Is(err, errdefs.KindUnauthenticated) || !strings.Contains(err.Error(), "invalid x-api-key") ||
		!strings.Contains(strings.Join(errdefs.Hints(err), " "), "hangar ai login claude") {
		t.Fatalf("bad key = %v", err)
	}
	if _, err := New(Options{Name: "claude", BaseURL: srv.URL, APIKey: "good"}).Chat(t.Context(), llm.Request{}, nil); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("empty conversation = %v", err)
	}
}
