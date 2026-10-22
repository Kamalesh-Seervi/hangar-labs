package gemini

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/oauth2"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/llm"
)

var conversation = llm.Request{
	System: "be brief",
	Messages: []llm.Message{
		{Role: llm.RoleUser, Content: "why is web down?"},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{
			{ID: syntheticID + "ab_1", Name: "describe", Arguments: json.RawMessage(`{"name":"web"}`), Signature: "c2lnLTE="},
			{ID: "server-id", Name: "logs", Arguments: json.RawMessage(`{"pod":`)},
		}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: syntheticID + "ab_1", Name: "describe", Content: "CrashLoopBackOff"}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "server-id", Name: "logs", Content: "bad arguments", IsError: true}},
		{Role: llm.RoleUser, Content: "Call submit_report now."},
	},
	Tools: []llm.Tool{
		{Name: "describe", Description: "describe an object", Parameters: map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"name", "ghost"},
			"properties": map[string]any{
				"name":  map[string]any{"type": "string", "description": "object name", "format": "hostname"},
				"kind":  map[string]any{"type": "string", "enum": []string{"Pod", "Deployment"}},
				"count": map[string]any{"type": []any{"integer", "null"}, "minimum": 0, "maximum": 50},
				"tags":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "maxItems": 5},
				"meta":  map[string]any{"type": "object", "properties": map[string]any{}},
			},
		}},
		{Name: "list", Description: "list problems", Parameters: map[string]any{"type": "object", "properties": map[string]any{}, "required": []string{}}},
	},
	ToolChoice: "describe",
}

func normalize(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m any
	_ = json.Unmarshal(raw, &m)
	out, _ := json.Marshal(m)
	return string(out)
}

func TestRequest(t *testing.T) {
	t.Parallel()
	r, schema := New(Options{Model: "models/gemini-x"}).request(conversation)
	if schema != "" {
		t.Fatalf("schema tool = %q", schema)
	}
	want := `{"contents":[` +
		`{"parts":[{"text":"why is web down?"}],"role":"user"},` +
		`{"parts":[{"functionCall":{"args":{"name":"web"},"name":"describe"},"thoughtSignature":"c2lnLTE="},{"functionCall":{"args":{},"id":"server-id","name":"logs"}}],"role":"model"},` +
		`{"parts":[{"functionResponse":{"name":"describe","response":{"output":"CrashLoopBackOff"}}},{"functionResponse":{"id":"server-id","name":"logs","response":{"error":"bad arguments"}}},{"text":"Call submit_report now."}],"role":"user"}],` +
		`"systemInstruction":{"parts":[{"text":"be brief"}]},` +
		`"toolConfig":{"functionCallingConfig":{"allowedFunctionNames":["describe"],"mode":"ANY"}},` +
		`"tools":[{"functionDeclarations":[` +
		`{"description":"describe an object","name":"describe","parameters":{"properties":{` +
		`"count":{"maximum":50,"minimum":0,"nullable":true,"type":"INTEGER"},` +
		`"kind":{"enum":["Pod","Deployment"],"type":"STRING"},` +
		`"meta":{"type":"OBJECT"},` +
		`"name":{"description":"object name","type":"STRING"},` +
		`"tags":{"items":{"type":"STRING"},"maxItems":5,"type":"ARRAY"}` +
		`},"required":["name"],"type":"OBJECT"}},` +
		`{"description":"list problems","name":"list"}]}]}`
	if got := normalize(t, r); got != normalize(t, json.RawMessage(want)) {
		t.Fatalf("request:\n got %s\nwant %s", got, normalize(t, json.RawMessage(want)))
	}

	for choice, want := range map[string]string{llm.ToolChoiceNone: `{"functionCallingConfig":{"mode":"NONE"}}`, llm.ToolChoiceRequired: `{"functionCallingConfig":{"mode":"ANY"}}`, "": "null"} {
		req := conversation
		req.ToolChoice = choice
		r, _ := New(Options{Model: "m"}).request(req)
		if got := normalize(t, r.ToolConfig); got != want {
			t.Errorf("tool choice %q = %s, want %s", choice, got, want)
		}
	}

	// Without tools the history is flattened to text.
	req := conversation
	req.Tools, req.ToolChoice = nil, ""
	r, _ = New(Options{Model: "m"}).request(req)
	if raw := normalize(t, r); strings.Contains(raw, "functionCall") || strings.Contains(raw, "functionResponse") || r.Tools != nil {
		t.Fatalf("flattened = %s", raw)
	}
}

type captured struct {
	uri, key, auth, project string
	body                    map[string]any
}

func server(t *testing.T, c *captured, reply func(w http.ResponseWriter, r *http.Request)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.uri, c.key, c.auth, c.project = r.URL.RequestURI(), r.Header.Get("x-goog-api-key"), r.Header.Get("Authorization"), r.Header.Get("x-goog-user-project")
		raw, _ := io.ReadAll(r.Body)
		c.body = map[string]any{}
		_ = json.Unmarshal(raw, &c.body)
		reply(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

const callReply = `{"candidates":[{"content":{"role":"model","parts":[
	{"text":"Checking logs."},
	{"functionCall":{"name":"logs","args":{"pod":"web"}},"thoughtSignature":"c2ln"},
	{"functionCall":{"name":"events","args":{}}}]},"finishReason":"STOP"}],
	"usageMetadata":{"promptTokenCount":120,"candidatesTokenCount":15,"thoughtsTokenCount":40,"totalTokenCount":175},"modelVersion":"gemini-x-001"}`

func TestChat(t *testing.T) {
	t.Parallel()
	var c captured
	srv := server(t, &c, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, callReply) })
	p := New(Options{Name: "gem", BaseURL: srv.URL + "/v1beta", APIKey: "AIza-test", Model: "gemini-x"})
	resp, err := p.Chat(t.Context(), conversation, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.uri != "/v1beta/models/gemini-x:generateContent" || c.key != "AIza-test" || c.auth != "" {
		t.Fatalf("request: uri %q key %q auth %q", c.uri, c.key, c.auth)
	}
	if resp.Text != "Checking logs." || len(resp.ToolCalls) != 2 || resp.StopReason != llm.StopToolUse || resp.Model != "gemini-x-001" ||
		resp.Usage != (llm.Usage{InputTokens: 120, OutputTokens: 55}) {
		t.Fatalf("response = %+v", resp)
	}
	first, second := resp.ToolCalls[0], resp.ToolCalls[1]
	if first.Name != "logs" || string(first.Arguments) != `{"pod":"web"}` || first.Signature != "c2ln" || second.Signature != "" {
		t.Fatalf("calls = %+v", resp.ToolCalls)
	}
	if !strings.HasPrefix(first.ID, syntheticID) || first.ID == second.ID {
		t.Fatalf("calls need unique hangar IDs: %q, %q", first.ID, second.ID)
	}
	again, _ := p.Chat(t.Context(), conversation, nil)
	if again.ToolCalls[0].ID == first.ID || again.ToolCalls[1].ID == second.ID {
		t.Fatal("IDs must be unique across steps, citations rely on them")
	}

	// The calls round-trip: synthetic IDs are not sent, signatures are.
	next := llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "q"}, resp.Message()}}
	for _, tc := range resp.ToolCalls {
		next.Messages = append(next.Messages, llm.Message{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: tc.ID, Name: tc.Name, Content: "ok"}})
	}
	next.Tools = conversation.Tools
	r, _ := p.request(next)
	raw := normalize(t, r.Contents)
	if strings.Contains(raw, syntheticID) || !strings.Contains(raw, `"thoughtSignature":"c2ln"`) {
		t.Fatalf("round trip = %s", raw)
	}
}

func TestStream(t *testing.T) {
	t.Parallel()
	var c captured
	srv := server(t, &c, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(r.URL.Path, "cut") {
			_, _ = io.WriteString(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"Hal"}]}}]}`+"\n\n")
			return
		}
		_, _ = io.WriteString(w, strings.Join([]string{
			`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"The pod "}]}}],"modelVersion":"gemini-x"}`,
			``,
			`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"thinks","thought":true},{"text":"is OOMKilled."}]}}]}`,
			``,
			`data: {"candidates":[{"content":{"role":"model","parts":[{"text":""}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":50,"candidatesTokenCount":7}}`,
			``,
		}, "\n"))
	})
	var streamed strings.Builder
	p := New(Options{Name: "gem", BaseURL: srv.URL, APIKey: "k", Model: "gemini-x"})
	resp, err := p.Chat(t.Context(), llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "why?"}}}, func(d string) { streamed.WriteString(d) })
	if err != nil {
		t.Fatal(err)
	}
	if c.uri != "/v1beta/models/gemini-x:streamGenerateContent?alt=sse" || streamed.String() != "The pod is OOMKilled." || resp.Text != streamed.String() ||
		resp.StopReason != llm.StopEnd || resp.Usage != (llm.Usage{InputTokens: 50, OutputTokens: 7}) {
		t.Fatalf("uri %q, streamed %q, resp %+v", c.uri, streamed.String(), resp)
	}
	_, err = New(Options{BaseURL: srv.URL, APIKey: "k", Model: "cut"}).Chat(t.Context(), llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "q"}}}, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "ended early") {
		t.Fatalf("truncated stream = %v", err)
	}
}

func TestFailures(t *testing.T) {
	t.Parallel()
	var c captured
	srv := server(t, &c, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "blocked"):
			_, _ = io.WriteString(w, `{"promptFeedback":{"blockReason":"SAFETY"},"usageMetadata":{"promptTokenCount":5}}`)
		case strings.Contains(r.URL.Path, "structured"):
			_, _ = io.WriteString(w, `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"respond","args":{"verdict":"oom"}}}]},"finishReason":"STOP"}]}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"code":400,"message":"API key not valid. Please pass a valid API key.","status":"INVALID_ARGUMENT"}}`)
		}
	})
	q := llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "q"}}}
	_, err := New(Options{Name: "gem", BaseURL: srv.URL, APIKey: "bad", Model: "m"}).Chat(t.Context(), q, nil)
	if !errdefs.Is(err, errdefs.KindUnauthenticated) || !strings.Contains(strings.Join(errdefs.Hints(err), " "), "hangar ai login gem") {
		t.Fatalf("bad key = %v", err)
	}
	_, err = New(Options{Name: "gem", BaseURL: srv.URL, APIKey: "k", Model: "blocked"}).Chat(t.Context(), q, nil)
	if !errdefs.Is(err, errdefs.KindInvalidArgument) || !strings.Contains(err.Error(), "SAFETY") {
		t.Fatalf("blocked = %v", err)
	}
	q.Schema = &llm.Schema{Name: "v", Schema: map[string]any{"type": "object", "properties": map[string]any{"verdict": map[string]any{"type": "string"}}}}
	resp, err := New(Options{Name: "gem", BaseURL: srv.URL, APIKey: "k", Model: "structured"}).Chat(t.Context(), q, nil)
	if err != nil || resp.Text != `{"verdict":"oom"}` || len(resp.ToolCalls) != 0 || resp.StopReason != llm.StopEnd {
		t.Fatalf("structured = %+v, %v", resp, err)
	}
	if _, err := New(Options{Name: "gem", BaseURL: srv.URL, APIKey: "k", Model: "m"}).Chat(t.Context(), llm.Request{}, nil); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("empty conversation = %v", err)
	}
}

func TestVertex(t *testing.T) {
	t.Parallel()
	var c captured
	srv := server(t, &c, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1beta1/publishers/google/models"):
			if r.URL.Query().Get("pageToken") == "" {
				_, _ = io.WriteString(w, `{"publisherModels":[{"name":"publishers/google/models/gemini-2.5-flash"},{"name":"publishers/google/models/imagen-4"}],"nextPageToken":"p2"}`)
				return
			}
			_, _ = io.WriteString(w, `{"publisherModels":[{"name":"publishers/google/models/gemini-2.5-pro"}]}`)
		case strings.Contains(r.URL.Path, "denied"):
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":{"code":403,"message":"Vertex AI API has not been used in project acme","status":"PERMISSION_DENIED"}}`)
		default:
			_, _ = io.WriteString(w, callReply)
		}
	})
	ts := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "ya29.test"})
	v := &Vertex{Project: "acme", Location: "europe-west4"}
	p := New(Options{Name: "vertex", BaseURL: srv.URL, Model: "gemini-2.5-flash", Vertex: v, TokenSource: ts})
	if _, err := p.Chat(t.Context(), conversation, nil); err != nil {
		t.Fatal(err)
	}
	if c.uri != "/v1/projects/acme/locations/europe-west4/publishers/google/models/gemini-2.5-flash:generateContent" ||
		c.auth != "Bearer ya29.test" || c.project != "acme" || c.key != "" {
		t.Fatalf("vertex request: uri %q auth %q project %q key %q", c.uri, c.auth, c.project, c.key)
	}
	models, err := p.Models(t.Context())
	if err != nil || strings.Join(models, ",") != "gemini-2.5-flash,gemini-2.5-pro" {
		t.Fatalf("vertex models = %v, %v", models, err)
	}
	_, err = New(Options{Name: "vertex", BaseURL: srv.URL, Model: "denied", Vertex: v, TokenSource: ts}).Chat(t.Context(), conversation, nil)
	if !errdefs.Is(err, errdefs.KindPermissionDenied) || !strings.Contains(strings.Join(errdefs.Hints(err), " "), "aiplatform.googleapis.com --project acme") {
		t.Fatalf("denied = %v (hints %v)", err, errdefs.Hints(err))
	}

	if got := New(Options{Model: "m", Vertex: &Vertex{Project: "p", Location: "global"}, TokenSource: ts}).c.BaseURL; got != "https://aiplatform.googleapis.com" {
		t.Fatalf("global endpoint = %q", got)
	}
	if got := New(Options{Model: "m", Vertex: v, TokenSource: ts}).c.BaseURL; got != "https://europe-west4-aiplatform.googleapis.com" {
		t.Fatalf("regional endpoint = %q", got)
	}
}

func TestModels(t *testing.T) {
	t.Parallel()
	var c captured
	srv := server(t, &c, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("pageToken") == "" {
			_, _ = io.WriteString(w, `{"models":[{"name":"models/gemini-2.5-flash","supportedGenerationMethods":["generateContent","countTokens"]},{"name":"models/text-embedding-004","supportedGenerationMethods":["embedContent"]}],"nextPageToken":"n"}`)
			return
		}
		_, _ = io.WriteString(w, `{"models":[{"name":"models/gemini-3-pro-preview","supportedGenerationMethods":["generateContent"]}]}`)
	})
	models, err := New(Options{Name: "gem", BaseURL: srv.URL, APIKey: "k"}).Models(t.Context())
	if err != nil || strings.Join(models, ",") != "gemini-2.5-flash,gemini-3-pro-preview" || c.key != "k" {
		t.Fatalf("models = %v, %v", models, err)
	}
}

func TestOpenAPISchema(t *testing.T) {
	t.Parallel()
	got := normalize(t, openAPISchema(map[string]any{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"type":    "object",
		"properties": map[string]any{
			"level": map[string]any{"enum": []any{1, 2}},
			"when":  map[string]any{"type": "string", "format": "date-time"},
			"any":   map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "integer", "enum": []any{1}}}},
		},
		"required": []any{"level"},
	}))
	want := `{"properties":{"any":{"anyOf":[{"type":"STRING"},{"type":"INTEGER"}]},"level":{"enum":["1","2"],"type":"STRING"},"when":{"format":"date-time","type":"STRING"}},"required":["level"],"type":"OBJECT"}`
	if got != want {
		t.Fatalf("schema:\n got %s\nwant %s", got, want)
	}
	if parameters(nil) != nil || parameters(map[string]any{"type": "object"}) != nil {
		t.Fatal("functions without parameters must not declare an empty object")
	}
}
