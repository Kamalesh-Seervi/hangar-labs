// Package gemini implements llm.Provider for Google's Gemini models on the
// Gemini API (with an API key) or on Vertex AI (with Application Default
// Credentials, as set up by 'gcloud auth application-default login').
//
// Like the other providers it speaks the REST wire format over net/http
// rather than through the SDK, which would add megabytes to the binary.
package gemini

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/llm"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/llm/llmhttp"
)

// DefaultBaseURL is the Gemini API.
const DefaultBaseURL = "https://generativelanguage.googleapis.com"

const (
	cloudPlatformScope = "https://www.googleapis.com/auth/cloud-platform"
	// schemaTool is the forced function that carries structured output.
	schemaTool = "respond"
	// syntheticID prefixes the IDs hangar gives function calls that came
	// without one; they are not sent back to the API.
	syntheticID = "hangar_call_"
	maxPages    = 20
	adcHint     = "refresh Google credentials: gcloud auth application-default login"
)

// Options configure the provider.
type Options struct {
	Name string
	// BaseURL overrides the API endpoint (a proxy or a test server).
	BaseURL    string
	APIKey     string
	Model      string
	Vertex     *Vertex
	HTTPClient *http.Client
	// MaxRetries retries rate limits, server errors and failed connections.
	MaxRetries int
	// TokenSource authenticates Vertex AI requests; nil uses Application
	// Default Credentials.
	TokenSource oauth2.TokenSource
}

// Vertex selects Vertex AI in a Google Cloud project and location.
type Vertex struct {
	Project  string
	Location string
}

// Provider talks to Gemini.
type Provider struct {
	o     Options
	c     *llmhttp.Client
	model string
	// chat is the generateContent path; streamGenerateContent is derived.
	chat string

	mu sync.Mutex
	ts oauth2.TokenSource

	idPrefix string
	seq      atomic.Uint64
}

var _ llm.Provider = (*Provider)(nil)

// New returns a provider.
func New(o Options) *Provider {
	hc := o.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 5 * time.Minute}
	}
	p := &Provider{o: o, ts: o.TokenSource, model: modelID(o.Model), idPrefix: randomHex(4)}
	c := &llmhttp.Client{Provider: o.Name, HTTP: hc, MaxRetries: o.MaxRetries}
	if v := o.Vertex; v != nil {
		base := llmhttp.TrimBase(o.BaseURL, "")
		if base == "" {
			base = "https://" + v.Location + "-aiplatform.googleapis.com"
			if v.Location == "global" {
				base = "https://aiplatform.googleapis.com"
			}
		}
		c.BaseURL = base
		c.AuthHint = adcHint
		c.Header = func(ctx context.Context, h http.Header) error {
			tok, err := p.token(ctx)
			if err != nil {
				return err
			}
			h.Set("Authorization", "Bearer "+tok)
			h.Set("x-goog-user-project", v.Project)
			return nil
		}
		p.chat = "/v1/projects/" + url.PathEscape(v.Project) + "/locations/" + url.PathEscape(v.Location) +
			"/publishers/google/models/" + url.PathEscape(p.model)
	} else {
		base := llmhttp.TrimBase(o.BaseURL, "/v1beta")
		if base == "" {
			base = DefaultBaseURL
		}
		c.BaseURL = base
		key := o.APIKey
		c.Header = func(_ context.Context, h http.Header) error {
			if key != "" {
				h.Set("x-goog-api-key", key)
			}
			return nil
		}
		// The Gemini API reports a bad or missing key as 400 or 403.
		c.Status = func(status int, msg string) int {
			if strings.Contains(msg, "API key not valid") || strings.Contains(msg, "API_KEY_INVALID") || strings.Contains(msg, "unregistered callers") {
				return http.StatusUnauthorized
			}
			return status
		}
		p.chat = "/v1beta/models/" + url.PathEscape(p.model)
	}
	p.c = c
	return p
}

// modelID accepts "gemini-2.5-flash", "models/..." and "publishers/google/models/...".
func modelID(m string) string {
	if i := strings.LastIndex(m, "/"); i >= 0 {
		return m[i+1:]
	}
	return m
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (p *Provider) Name() string  { return p.o.Name }
func (p *Provider) Model() string { return p.o.Model }
func (p *Provider) Local() bool   { return false }

// token returns a Vertex AI access token, finding credentials on first use.
func (p *Provider) token(ctx context.Context) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ts == nil {
		// Token sources keep the context for later refreshes, so it must
		// outlive this request.
		creds, err := google.FindDefaultCredentials(context.WithoutCancel(ctx), cloudPlatformScope)
		if err != nil {
			return "", errdefs.WithHint(errdefs.Wrap(errdefs.KindUnauthenticated, fmt.Errorf("%s: finding Google credentials: %w", p.o.Name, err)), adcHint)
		}
		p.ts = oauth2.ReuseTokenSource(nil, creds.TokenSource)
	}
	tok, err := p.ts.Token()
	if err != nil {
		return "", errdefs.WithHint(errdefs.Wrap(errdefs.KindUnauthenticated, fmt.Errorf("%s: getting a Google access token: %w", p.o.Name, err)), adcHint)
	}
	return tok.AccessToken, nil
}

// Wire format of generateContent.
type (
	request struct {
		Contents          []content         `json:"contents"`
		SystemInstruction *content          `json:"systemInstruction,omitempty"`
		Tools             []toolSet         `json:"tools,omitempty"`
		ToolConfig        *toolConfig       `json:"toolConfig,omitempty"`
		GenerationConfig  *generationConfig `json:"generationConfig,omitempty"`
	}
	content struct {
		Role  string `json:"role,omitempty"`
		Parts []part `json:"parts"`
	}
	part struct {
		Text             string            `json:"text,omitempty"`
		Thought          bool              `json:"thought,omitempty"`
		FunctionCall     *functionCall     `json:"functionCall,omitempty"`
		FunctionResponse *functionResponse `json:"functionResponse,omitempty"`
		ThoughtSignature string            `json:"thoughtSignature,omitempty"`
	}
	functionCall struct {
		ID   string          `json:"id,omitempty"`
		Name string          `json:"name"`
		Args json.RawMessage `json:"args,omitempty"`
	}
	functionResponse struct {
		ID       string         `json:"id,omitempty"`
		Name     string         `json:"name"`
		Response map[string]any `json:"response"`
	}
	toolSet struct {
		FunctionDeclarations []functionDeclaration `json:"functionDeclarations"`
	}
	functionDeclaration struct {
		Name        string         `json:"name"`
		Description string         `json:"description,omitempty"`
		Parameters  map[string]any `json:"parameters,omitempty"`
	}
	toolConfig struct {
		FunctionCallingConfig functionCallingConfig `json:"functionCallingConfig"`
	}
	functionCallingConfig struct {
		Mode                 string   `json:"mode"`
		AllowedFunctionNames []string `json:"allowedFunctionNames,omitempty"`
	}
	// generationConfig leaves maxOutputTokens unset: Gemini counts thinking
	// toward it (a small limit can leave no room for the answer) and rejects
	// values above a model's own limit.
	generationConfig struct {
		Temperature *float64 `json:"temperature,omitempty"`
	}
	usage struct {
		PromptTokenCount        int `json:"promptTokenCount"`
		CandidatesTokenCount    int `json:"candidatesTokenCount"`
		ThoughtsTokenCount      int `json:"thoughtsTokenCount"`
		ToolUsePromptTokenCount int `json:"toolUsePromptTokenCount"`
	}
	response struct {
		Candidates []struct {
			Content      content `json:"content"`
			FinishReason string  `json:"finishReason"`
		} `json:"candidates"`
		PromptFeedback *struct {
			BlockReason string `json:"blockReason"`
		} `json:"promptFeedback"`
		UsageMetadata *usage `json:"usageMetadata"`
		ModelVersion  string `json:"modelVersion"`
		Error         *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
)

func (p *Provider) request(req llm.Request) (request, string) {
	var r request
	if req.System != "" {
		r.SystemInstruction = &content{Parts: []part{{Text: req.System}}}
	}
	if req.Temperature != nil {
		r.GenerationConfig = &generationConfig{Temperature: req.Temperature}
	}
	tools, choice, schemaName := req.Tools, req.ToolChoice, ""
	if req.Schema != nil {
		tools = append(slices.Clip(tools), llm.Tool{Name: schemaTool, Description: "Respond with the requested JSON object.", Parameters: req.Schema.Schema})
		choice, schemaName = schemaTool, schemaTool
	}
	if len(tools) > 0 {
		decls := make([]functionDeclaration, 0, len(tools))
		for _, t := range tools {
			decls = append(decls, functionDeclaration{Name: t.Name, Description: t.Description, Parameters: parameters(t.Parameters)})
		}
		r.Tools = []toolSet{{FunctionDeclarations: decls}}
		switch choice {
		case "":
		case llm.ToolChoiceNone:
			r.ToolConfig = &toolConfig{FunctionCallingConfig: functionCallingConfig{Mode: "NONE"}}
		case llm.ToolChoiceRequired:
			r.ToolConfig = &toolConfig{FunctionCallingConfig: functionCallingConfig{Mode: "ANY"}}
		default:
			r.ToolConfig = &toolConfig{FunctionCallingConfig: functionCallingConfig{Mode: "ANY", AllowedFunctionNames: []string{choice}}}
		}
	}
	r.Contents = contents(llm.FlattenTools(req.Messages, len(tools)))
	return r, schemaName
}

// contents converts a conversation. Consecutive turns of one role merge,
// keeping user and model turns alternating (function responses are user
// content), and empty text is dropped because the API rejects empty parts.
func contents(msgs []llm.Message) []content {
	out := make([]content, 0, len(msgs))
	add := func(role string, parts ...part) {
		if len(parts) == 0 {
			return
		}
		if n := len(out); n > 0 && out[n-1].Role == role {
			out[n-1].Parts = append(out[n-1].Parts, parts...)
			return
		}
		out = append(out, content{Role: role, Parts: parts})
	}
	for i := range msgs {
		m := &msgs[i]
		switch m.Role {
		case llm.RoleUser:
			if strings.TrimSpace(m.Content) != "" {
				add("user", part{Text: m.Content})
			}
		case llm.RoleAssistant:
			var parts []part
			if strings.TrimSpace(m.Content) != "" {
				parts = append(parts, part{Text: m.Content})
			}
			for _, c := range m.ToolCalls {
				parts = append(parts, part{
					FunctionCall:     &functionCall{ID: wireID(c.ID), Name: c.Name, Args: llm.ValidObject(c.Arguments)},
					ThoughtSignature: c.Signature,
				})
			}
			add("model", parts...)
		case llm.RoleTool:
			if r := m.ToolResult; r != nil {
				key := "output"
				if r.IsError {
					key = "error"
				}
				add("user", part{FunctionResponse: &functionResponse{ID: wireID(r.CallID), Name: r.Name, Response: map[string]any{key: r.Content}}})
			}
		}
	}
	return out
}

func wireID(id string) string {
	if strings.HasPrefix(id, syntheticID) {
		return ""
	}
	return id
}

// Chat implements llm.Provider.
func (p *Provider) Chat(ctx context.Context, req llm.Request, onText llm.OnText) (*llm.Response, error) {
	body, schemaName := p.request(req)
	if len(body.Contents) == 0 {
		return nil, p.c.Error(http.StatusBadRequest, "the conversation is empty", nil)
	}
	path := p.chat + ":generateContent"
	if onText != nil {
		path = p.chat + ":streamGenerateContent?alt=sse"
	}
	resp, err := p.c.PostJSON(ctx, path, body, onText != nil)
	if err != nil {
		return nil, p.explain(err)
	}
	defer func() { _ = resp.Body.Close() }()
	a := &accumulator{p: p, schemaName: schemaName, onText: onText}
	if onText == nil {
		var r response
		if err := p.c.Decode(resp, &r); err != nil {
			return nil, err
		}
		if err := a.add(&r); err != nil {
			return nil, err
		}
		return a.result()
	}
	err = llmhttp.Events(resp.Body, func(_ string, data []byte) error {
		var r response
		if err := json.Unmarshal(data, &r); err != nil {
			return p.c.Error(0, "", fmt.Errorf("decoding a stream chunk: %w", err))
		}
		return a.add(&r)
	})
	if err != nil {
		return nil, p.c.Error(0, "", err)
	}
	if a.finish == "" && a.blocked == "" {
		return nil, p.c.Error(0, "", errors.New("the response stream ended early"))
	}
	return a.result()
}

// explain adds Vertex-specific advice to permission errors.
func (p *Provider) explain(err error) error {
	if v := p.o.Vertex; v != nil && errdefs.Is(err, errdefs.KindPermissionDenied) {
		return errdefs.WithHint(err, fmt.Sprintf("enable Vertex AI in project %s (gcloud services enable aiplatform.googleapis.com --project %s) and grant your account roles/aiplatform.user", v.Project, v.Project))
	}
	return err
}

// accumulator merges a response, or the chunks of a streamed one.
type accumulator struct {
	p          *Provider
	schemaName string
	onText     llm.OnText

	text    strings.Builder
	schema  json.RawMessage
	calls   []llm.ToolCall
	finish  string
	blocked string
	usage   *usage
	model   string
}

func (a *accumulator) add(r *response) error {
	if r.Error != nil {
		return a.p.c.Error(r.Error.Code, r.Error.Message, nil)
	}
	if r.ModelVersion != "" {
		a.model = r.ModelVersion
	}
	if r.UsageMetadata != nil {
		a.usage = r.UsageMetadata
	}
	if r.PromptFeedback != nil && r.PromptFeedback.BlockReason != "" {
		a.blocked = r.PromptFeedback.BlockReason
	}
	if len(r.Candidates) == 0 {
		return nil
	}
	c := &r.Candidates[0]
	for i := range c.Content.Parts {
		pt := &c.Content.Parts[i]
		switch {
		case pt.FunctionCall != nil:
			fc := pt.FunctionCall
			args := llm.ValidObject(fc.Args)
			if a.schemaName != "" && fc.Name == a.schemaName {
				a.schema = args
				continue
			}
			id := fc.ID
			if id == "" {
				id = syntheticID + a.p.idPrefix + "_" + strconv.FormatUint(a.p.seq.Add(1), 10)
			}
			a.calls = append(a.calls, llm.ToolCall{ID: id, Name: fc.Name, Arguments: args, Signature: pt.ThoughtSignature})
		case pt.Thought:
			// Thought summaries are not part of the answer.
		case pt.Text != "":
			a.text.WriteString(pt.Text)
			if a.onText != nil {
				a.onText(pt.Text)
			}
		}
	}
	if c.FinishReason != "" {
		a.finish = c.FinishReason
	}
	return nil
}

func (a *accumulator) result() (*llm.Response, error) {
	if a.blocked != "" && a.text.Len() == 0 && len(a.calls) == 0 && a.schema == nil {
		return nil, errdefs.WithHint(errdefs.Newf(errdefs.KindInvalidArgument, "%s: Gemini blocked the prompt (%s)", a.p.o.Name, a.blocked),
			"rephrase the question, or use another provider for this target")
	}
	out := &llm.Response{Text: a.text.String(), ToolCalls: a.calls, StopReason: stopReason(a.finish), Model: a.model}
	if a.schema != nil {
		out.Text, out.StopReason = string(a.schema), llm.StopEnd
	}
	if out.Model == "" {
		out.Model = a.p.model
	}
	if u := a.usage; u != nil {
		out.Usage = llm.Usage{InputTokens: u.PromptTokenCount + u.ToolUsePromptTokenCount, OutputTokens: u.CandidatesTokenCount + u.ThoughtsTokenCount}
	}
	if len(out.ToolCalls) > 0 {
		out.StopReason = llm.StopToolUse
	}
	return out, nil
}

func stopReason(s string) llm.StopReason {
	switch s {
	case "STOP":
		return llm.StopEnd
	case "MAX_TOKENS":
		return llm.StopMaxTokens
	default:
		return llm.StopOther
	}
}

// parameters converts a tool's JSON Schema for a function declaration. A
// function without parameters has none: Gemini rejects an object schema
// with empty properties.
func parameters(s map[string]any) map[string]any {
	if props, _ := s["properties"].(map[string]any); len(props) == 0 {
		return nil
	}
	return openAPISchema(s)
}

// openAPISchema converts JSON Schema to the OpenAPI subset Gemini accepts:
// upper-case types, nullable instead of type lists, string-only enums, only
// required properties that exist, and no other keywords (the API rejects
// additionalProperties, for one).
func openAPISchema(s map[string]any) map[string]any {
	out := make(map[string]any, len(s))
	for k, v := range s {
		switch k {
		case "type":
			for _, t := range stringList(v) {
				if t == "null" {
					out["nullable"] = true
				} else if _, set := out["type"]; !set {
					out["type"] = strings.ToUpper(t)
				}
			}
		case "description", "title", "nullable", "minItems", "maxItems", "minimum", "maximum", "minLength", "maxLength", "minProperties", "maxProperties":
			out[k] = v
		case "format":
			if f, _ := v.(string); f == "date-time" || f == "int32" || f == "int64" || f == "float" || f == "double" {
				out[k] = f
			}
		case "properties":
			if props, _ := v.(map[string]any); len(props) > 0 {
				conv := make(map[string]any, len(props))
				for name, ps := range props {
					if m, ok := ps.(map[string]any); ok {
						conv[name] = openAPISchema(m)
					}
				}
				out[k] = conv
			}
		case "items":
			if m, ok := v.(map[string]any); ok {
				out[k] = openAPISchema(m)
			}
		case "anyOf":
			if list, ok := v.([]any); ok {
				conv := make([]any, 0, len(list))
				for _, x := range list {
					if m, ok := x.(map[string]any); ok {
						conv = append(conv, openAPISchema(m))
					}
				}
				out[k] = conv
			}
		}
	}
	if enum := enumStrings(s["enum"]); len(enum) > 0 && (out["type"] == nil || out["type"] == "STRING") {
		out["type"], out["enum"] = "STRING", enum
	}
	if props, _ := out["properties"].(map[string]any); len(props) > 0 {
		var keep []string
		for _, name := range stringList(s["required"]) {
			if _, ok := props[name]; ok {
				keep = append(keep, name)
			}
		}
		if len(keep) > 0 {
			out["required"] = keep
		}
	}
	return out
}

func stringList(v any) []string {
	switch t := v.(type) {
	case string:
		return []string{t}
	case []string:
		return t
	case []any:
		out := make([]string, 0, len(t))
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func enumStrings(v any) []string {
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		out := make([]string, 0, len(t))
		for _, x := range t {
			out = append(out, fmt.Sprint(x))
		}
		return out
	}
	return nil
}

// Models implements llm.Provider.
func (p *Provider) Models(ctx context.Context) ([]string, error) {
	if p.o.Vertex != nil {
		return p.vertexModels(ctx)
	}
	var out []string
	token := ""
	for range maxPages {
		path := "/v1beta/models?pageSize=1000"
		if token != "" {
			path += "&pageToken=" + url.QueryEscape(token)
		}
		var page struct {
			Models []struct {
				Name    string   `json:"name"`
				Methods []string `json:"supportedGenerationMethods"`
			} `json:"models"`
			Next string `json:"nextPageToken"`
		}
		if err := p.get(ctx, path, &page); err != nil {
			return nil, err
		}
		for _, m := range page.Models {
			if slices.Contains(m.Methods, "generateContent") {
				out = append(out, modelID(m.Name))
			}
		}
		if page.Next == "" || page.Next == token {
			break
		}
		token = page.Next
	}
	return out, nil
}

// vertexModels lists Google's Gemini models in the Vertex AI Model Garden.
func (p *Provider) vertexModels(ctx context.Context) ([]string, error) {
	var out []string
	token := ""
	for range maxPages {
		path := "/v1beta1/publishers/google/models?pageSize=1000"
		if token != "" {
			path += "&pageToken=" + url.QueryEscape(token)
		}
		var page struct {
			Models []struct {
				Name string `json:"name"`
			} `json:"publisherModels"`
			Next string `json:"nextPageToken"`
		}
		if err := p.get(ctx, path, &page); err != nil {
			return nil, err
		}
		for _, m := range page.Models {
			if id := modelID(m.Name); strings.HasPrefix(id, "gemini") {
				out = append(out, id)
			}
		}
		if page.Next == "" || page.Next == token {
			break
		}
		token = page.Next
	}
	return out, nil
}

func (p *Provider) get(ctx context.Context, path string, v any) error {
	return p.explain(p.c.GetJSON(ctx, path, v))
}
