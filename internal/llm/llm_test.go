package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

func TestValidObject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ in, want string }{
		{"\t{\"a\":1}\n", `{"a":1}`},
		{`{"a":`, `{}`},
		{`[1]`, `{}`},
		{`"text"`, `{}`},
		{``, `{}`},
	} {
		if got := string(ValidObject(json.RawMessage(tc.in))); got != tc.want {
			t.Errorf("ValidObject(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestFlattenTools(t *testing.T) {
	t.Parallel()
	msgs := []Message{
		{Role: RoleUser, Content: "why?"},
		{Role: RoleAssistant, Content: "Checking.", ToolCalls: []ToolCall{{ID: "c1", Name: "logs", Arguments: json.RawMessage(`{"pod":"web"}`)}}},
		{Role: RoleTool, ToolResult: &ToolResult{CallID: "c1", Name: "logs", Content: "OOMKilled", IsError: true}},
	}
	if got := FlattenTools(msgs, 1); &got[0] != &msgs[0] {
		t.Fatal("with tools declared the history must be returned as is")
	}
	got := FlattenTools(msgs, 0)
	if len(got) != 3 || got[1].Role != RoleAssistant || len(got[1].ToolCalls) != 0 || got[2].Role != RoleUser || got[2].ToolResult != nil {
		t.Fatalf("flattened = %+v", got)
	}
	if got[1].Content != "Checking.\n[called logs (call c1) with {\"pod\":\"web\"}]" || got[2].Content != "[error of logs (call c1)]\nOOMKilled" {
		t.Fatalf("flattened text = %q / %q", got[1].Content, got[2].Content)
	}
	plain := []Message{{Role: RoleUser, Content: "hi"}}
	if got := FlattenTools(plain, 0); &got[0] != &plain[0] {
		t.Fatal("a history without tools must be returned as is")
	}
}

func TestHTTPError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status int
		kind   errdefs.Kind
	}{
		{http.StatusUnauthorized, errdefs.KindUnauthenticated},
		{http.StatusForbidden, errdefs.KindPermissionDenied},
		{http.StatusNotFound, errdefs.KindNotFound},
		{http.StatusTooManyRequests, errdefs.KindUnavailable},
		{http.StatusRequestEntityTooLarge, errdefs.KindInvalidArgument},
		{http.StatusBadRequest, errdefs.KindInvalidArgument},
		{529, errdefs.KindUnavailable},
		{0, errdefs.KindUnavailable},
		{http.StatusTeapot, errdefs.KindUnknown},
	} {
		if err := HTTPError("p", tc.status, "boom", nil); errdefs.KindOf(err) != tc.kind || !strings.Contains(err.Error(), "p: boom") {
			t.Errorf("status %d = %v (%v)", tc.status, err, errdefs.KindOf(err))
		}
	}
	err := HTTPErrorHint("vertex", http.StatusUnauthorized, strings.Repeat("x", 400), nil, "gcloud auth application-default login")
	if hints := errdefs.Hints(err); len(hints) != 1 || hints[0] != "gcloud auth application-default login" || len(err.Error()) > 330 {
		t.Fatalf("custom hint = %v, %v", err, hints)
	}
}

type fakeProvider struct{ local bool }

func (f fakeProvider) Name() string  { return "f" }
func (f fakeProvider) Model() string { return "m" }
func (f fakeProvider) Local() bool   { return f.local }
func (f fakeProvider) Chat(context.Context, Request, OnText) (*Response, error) {
	return &Response{}, nil
}
func (f fakeProvider) Models(context.Context) ([]string, error) { return nil, nil }

func TestAllowed(t *testing.T) {
	t.Parallel()
	if err := Allowed(config.DataPolicyLocalOnly, fakeProvider{}); !errdefs.Is(err, errdefs.KindPermissionDenied) {
		t.Fatalf("local-only to cloud = %v", err)
	}
	if err := Allowed(config.DataPolicyLocalOnly, fakeProvider{local: true}); err != nil {
		t.Fatalf("local-only to local = %v", err)
	}
	if err := Allowed(config.DataPolicyCloud, fakeProvider{}); err != nil {
		t.Fatalf("cloud = %v", err)
	}
	if !Redacts(config.DataPolicyRedactedCloud) || Redacts(config.DataPolicyCloud) {
		t.Fatal("Redacts")
	}
}
