package agent

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/mcphub"
)

// fakeCaller stands in for an MCP hub.
type fakeCaller struct {
	mu    sync.Mutex
	calls []string // "server/tool args"
	reply func(ctx context.Context, tool string) (string, bool, error)
}

func (f *fakeCaller) Call(ctx context.Context, server, tool string, args json.RawMessage) (string, bool, error) {
	f.mu.Lock()
	f.calls = append(f.calls, server+"/"+tool+" "+string(args))
	f.mu.Unlock()
	if f.reply != nil {
		return f.reply(ctx, tool)
	}
	return "ok from " + tool, false, nil
}

func (f *fakeCaller) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

var githubTools = []mcphub.ToolInfo{
	{Name: "get_issue", Description: "Get an issue.", ReadOnly: true, Allowed: true, InputSchema: map[string]any{
		"type": "object", "properties": map[string]any{"number": map[string]any{"type": "integer"}}, "required": []any{"number"},
	}},
	{Name: "search.code", Title: "Search code", ReadOnly: true, Allowed: true},
	{Name: "create_issue", Description: "Open an issue.", Allowed: true, Destructive: true},
	{Name: "delete_repo", Description: "Delete a repository.", Allowed: false, Destructive: true},
	{Name: "list_secrets", ReadOnly: true, Allowed: false},
}

func TestExternalToolName(t *testing.T) {
	t.Parallel()
	if got := ExternalToolName("github", "get_issue"); got != "github__get_issue" {
		t.Fatalf("got %q", got)
	}
	if got := ExternalToolName("my-docs", "search-Pages2"); got != "my-docs__search-Pages2" {
		t.Fatalf("got %q", got)
	}
	names := map[string]string{}
	for _, tool := range []string{"get.issue", "get issue", "get_issue", "get/issue", "получить", strings.Repeat("x", 80), strings.Repeat("x", 81)} {
		name := ExternalToolName("github", tool)
		if len(name) > 64 || strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") != "" {
			t.Errorf("%q -> %q is not a valid tool name", tool, name)
		}
		if prev, dup := names[name]; dup {
			t.Errorf("%q and %q both map to %q", prev, tool, name)
		}
		names[name] = tool
		if ExternalToolName("github", tool) != name {
			t.Errorf("%q: names must be stable", tool)
		}
		if server, ok := ExternalToolServer(name); !ok || server != "github" {
			t.Errorf("ExternalToolServer(%q) = %q, %v", name, server, ok)
		}
	}
	if !strings.HasPrefix(ExternalToolName("github", "get.issue"), "github__get_issue_") {
		t.Fatalf("got %q", ExternalToolName("github", "get.issue"))
	}
	if _, ok := ExternalToolServer("describe"); ok {
		t.Fatal("built-in tools belong to no server")
	}
}

func TestExternalReadToolsOnAttachedClusters(t *testing.T) {
	t.Parallel()
	env, st := newEnv(t, false)
	caller := &fakeCaller{}
	r := NewRegistry(false)
	added := r.AddExternalTools(caller, "github", githubTools, time.Minute)
	if !slices.Equal(added, []string{"github__get_issue", ExternalToolName("github", "search.code")}) {
		t.Fatalf("attached clusters get allowed read-only tools only: %v", added)
	}
	var spec string
	for _, s := range r.Specs() {
		if s.Name == "github__get_issue" {
			b, _ := json.Marshal(s)
			spec = string(b)
		}
	}
	if !strings.Contains(spec, `"description":"[external MCP server github] Get an issue."`) || !strings.Contains(spec, `"required":["number"]`) {
		t.Fatalf("spec = %s", spec)
	}

	out, isErr := call(t, r, env, "github__get_issue", map[string]int{"number": 7})
	if isErr || out != "ok from get_issue" {
		t.Fatalf("get_issue = %q, %v", out, isErr)
	}
	if caller.calls[0] != `github/get_issue {"number":7}` {
		t.Fatalf("calls = %q", caller.calls)
	}
	// The schema's required arguments are checked before calling the server.
	if out, isErr := call(t, r, env, "github__get_issue", map[string]any{}); !isErr || !strings.Contains(out, "missing required arguments: number") || caller.callCount() != 1 {
		t.Fatalf("missing argument = %q", out)
	}
	if out, isErr := call(t, r, env, "github__create_issue", nil); !isErr || !strings.Contains(out, "unknown tool") {
		t.Fatalf("change tools must not exist for attached clusters: %q", out)
	}
	audit, _ := st.Audit(t.Context(), 10)
	if len(audit) != 2 || audit[1].Tool != "github__get_issue" || audit[1].Outcome != "ok" {
		t.Fatalf("audit = %+v", audit)
	}
}

func TestExternalToolOutputIsRedactedAndErrorsReported(t *testing.T) {
	t.Parallel()
	env, st := newEnv(t, false)
	caller := &fakeCaller{reply: func(_ context.Context, tool string) (string, bool, error) {
		switch tool {
		case "get_issue":
			return "issue body; password=hunter2hunter2 " + strings.Repeat("y", DefaultMaxOutput), false, nil
		case "search.code":
			return "access denied for token ghp_abcdefghijklmnopqrstuvwxyz0123456789", true, nil
		}
		return "", false, errors.New("MCP server github: calling create_issue: connection refused")
	}}
	r := NewRegistry(false)
	r.AddExternalTools(caller, "github", githubTools, time.Minute)

	out, isErr := call(t, r, env, "github__get_issue", map[string]int{"number": 1})
	if isErr || strings.Contains(out, "hunter2") || !strings.Contains(out, "[truncated:") {
		t.Fatalf("output must be redacted and truncated: %.200q", out)
	}
	out, isErr = call(t, r, env, ExternalToolName("github", "search.code"), nil)
	if !isErr || !strings.Contains(out, "search.code on MCP server github failed: access denied") || strings.Contains(out, "ghp_abc") {
		t.Fatalf("tool error = %q", out)
	}
	audit, _ := st.Audit(t.Context(), 10)
	for _, e := range audit {
		if strings.Contains(e.Detail, "ghp_abc") || strings.Contains(e.Detail, "hunter2") {
			t.Fatalf("the audit log must not keep secrets: %+v", e)
		}
	}
	if audit[0].Outcome != "error" {
		t.Fatalf("audit = %+v", audit)
	}
}

func TestExternalChangeToolsNeedApproval(t *testing.T) {
	t.Parallel()
	env, st := newEnv(t, true)
	caller := &fakeCaller{reply: func(_ context.Context, tool string) (string, bool, error) {
		return "created issue #8, token=Zx9Zx9Zx9Zx9Zx9Zx9Zx9Zx9Zx9Zx9", false, nil
	}}
	r := NewRegistry(true)
	added := r.AddExternalTools(caller, "github", githubTools, time.Minute)
	if !slices.Contains(added, "github__create_issue") || slices.Contains(added, "github__delete_repo") {
		t.Fatalf("labs get allowed change tools: %v", added)
	}
	var desc string
	for _, s := range r.Specs() {
		if s.Name == "github__create_issue" {
			desc = s.Description
		}
	}
	if !strings.Contains(desc, "human approval") {
		t.Fatalf("description = %q", desc)
	}

	out, isErr := call(t, r, env, "github__create_issue", map[string]any{"title": "Pods crash", "labels": []string{"bug"}})
	if isErr || !strings.Contains(out, "NOT been applied") || !strings.Contains(out, "Call create_issue on MCP server github") {
		t.Fatalf("proposal = %s", out)
	}
	if caller.callCount() != 0 {
		t.Fatal("a proposal must not call the server")
	}
	pending, err := st.Approvals(t.Context(), ApprovalPending, 0)
	if err != nil || len(pending) != 1 {
		t.Fatalf("approvals = %+v, %v", pending, err)
	}
	ap := pending[0]
	if ap.Tool != "github__create_issue" || !strings.Contains(ap.Diff, "\"title\": \"Pods crash\"") ||
		!strings.Contains(ap.Rollback, "check the server's documentation") {
		t.Fatalf("approval = %+v", ap)
	}

	// After approval, a registry built the same way applies it.
	again := NewRegistry(true)
	again.AddExternalTools(caller, "github", githubTools, time.Minute)
	res, err := again.ApplyApproved(t.Context(), env, ap.Tool, ap.Arguments)
	if err != nil || !strings.Contains(res, "created issue #8") || strings.Contains(res, "Zx9Zx9Zx9") {
		t.Fatalf("apply = %q, %v", res, err)
	}
	if caller.calls[0] != `github/create_issue {"labels":["bug"],"title":"Pods crash"}` {
		t.Fatalf("calls = %q", caller.calls)
	}
	// Read-only external tools are no change tools.
	if _, err := again.ApplyApproved(t.Context(), env, "github__get_issue", nil); err == nil {
		t.Fatal("read-only tools cannot be applied")
	}
}

func TestExternalToolsUseTheServerTimeout(t *testing.T) {
	t.Parallel()
	env, _ := newEnv(t, false)
	caller := &fakeCaller{reply: func(ctx context.Context, _ string) (string, bool, error) {
		<-ctx.Done()
		return "", false, ctx.Err()
	}}
	r := NewRegistry(false)
	r.AddExternalTools(caller, "slow", []mcphub.ToolInfo{{Name: "wait", ReadOnly: true, Allowed: true}}, 50*time.Millisecond)
	start := time.Now()
	out, isErr := call(t, r, env, "slow__wait", nil)
	if !isErr || !strings.Contains(out, "deadline exceeded") || time.Since(start) > 10*time.Second {
		t.Fatalf("out = %q after %s", out, time.Since(start))
	}
	// Names already registered are kept.
	if added := r.AddExternalTools(caller, "slow", []mcphub.ToolInfo{{Name: "wait", ReadOnly: true, Allowed: true}}, time.Minute); len(added) != 0 {
		t.Fatalf("added = %v", added)
	}
}

func TestExternalSchema(t *testing.T) {
	t.Parallel()
	in := map[string]any{"required": []any{"a", 3}, "$schema": "https://json-schema.org/draft/2020-12/schema"}
	out := externalSchema(in)
	if out["type"] != "object" || out["properties"] == nil || !slices.Equal(out["required"].([]string), []string{"a"}) || out["$schema"] == nil {
		t.Fatalf("schema = %v", out)
	}
	if _, ok := in["type"]; ok {
		t.Fatal("the server's schema must not be modified")
	}
	if s := externalSchema(nil); s["type"] != "object" {
		t.Fatalf("nil schema = %v", s)
	}
}
