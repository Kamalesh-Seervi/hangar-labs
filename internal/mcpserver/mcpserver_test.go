package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/agent"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/aiops"
)

func connect(t *testing.T, lab bool) *mcp.ClientSession {
	t.Helper()
	env := &agent.Env{Target: "lab/dev", Lab: lab}
	problems := []aiops.Problem{{
		ID: "01PROBLEMID000000000000ABC", Title: "Deployment shop/web is crash-looping", Severity: aiops.SeverityCritical,
		Status: aiops.StatusOpen, Findings: []aiops.Finding{{Rule: aiops.RuleCrashLoop, Object: aiops.ObjectRef{Kind: "Pod", Namespace: "shop", Name: "web-1"}, Detail: "exit 1"}},
	}}
	env.SetProblems(problems)
	srv := New(Options{
		Env: env, Registry: agent.NewRegistry(lab), Version: "test",
		Problems: func(context.Context) ([]aiops.Problem, error) { return problems, nil },
	})
	st, ct := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func text(t *testing.T, r *mcp.CallToolResult) string {
	t.Helper()
	var b strings.Builder
	for _, c := range r.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func TestTools(t *testing.T) {
	t.Parallel()
	cs := connect(t, false)
	ctx := t.Context()
	list, err := cs.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]*mcp.Tool{}
	for _, tl := range list.Tools {
		names[tl.Name] = tl
	}
	if names["describe"] == nil || names["search_runbooks"] == nil || names["rollout_undo"] != nil {
		t.Fatalf("attached clusters must get read tools only: %v", names)
	}
	if !names["describe"].Annotations.ReadOnlyHint {
		t.Fatal("read tools must be annotated read-only")
	}

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "list_problems", Arguments: map[string]any{}})
	if err != nil || res.IsError || !strings.Contains(text(t, res), "crash-looping") {
		t.Fatalf("list_problems = %+v, %v", res, err)
	}
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "search_runbooks", Arguments: map[string]any{"query": "image pull"}})
	if err != nil || !strings.Contains(text(t, res), "ImagePullBackOff") {
		t.Fatalf("search_runbooks = %v, %v", text(t, res), err)
	}
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "describe", Arguments: map[string]any{"kind": "Pod"}})
	if err != nil || !res.IsError || !strings.Contains(text(t, res), "missing required arguments") {
		t.Fatalf("invalid call = %+v, %v", res, err)
	}
}

func TestLabWriteToolsAreAnnotatedDestructive(t *testing.T) {
	t.Parallel()
	cs := connect(t, true)
	list, err := cs.ListTools(t.Context(), &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range list.Tools {
		if tl.Name == "rollout_undo" {
			if tl.Annotations.ReadOnlyHint || tl.Annotations.DestructiveHint == nil || !*tl.Annotations.DestructiveHint ||
				!strings.Contains(tl.Description, "NOT applied") {
				t.Fatalf("rollout_undo = %+v", tl)
			}
			schema, _ := json.Marshal(tl.InputSchema)
			if !strings.Contains(string(schema), `"namespace"`) {
				t.Fatalf("schema = %s", schema)
			}
			return
		}
	}
	t.Fatal("labs must offer change tools")
}

func TestResourcesAndPrompts(t *testing.T) {
	t.Parallel()
	cs := connect(t, true)
	ctx := t.Context()
	r, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "hangar://problems"})
	if err != nil || !strings.Contains(r.Contents[0].Text, "crash-looping") {
		t.Fatalf("problems resource = %+v, %v", r, err)
	}
	r, err = cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "hangar://runbooks/oomkilled"})
	if err != nil || !strings.Contains(r.Contents[0].Text, "OOMKilled") || r.Contents[0].MIMEType != "text/markdown" {
		t.Fatalf("runbook resource = %+v, %v", r, err)
	}
	p, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "investigate_problem", Arguments: map[string]string{"problem": "web"}})
	if err != nil || len(p.Messages) != 1 {
		t.Fatalf("prompt = %+v, %v", p, err)
	}
	msg := p.Messages[0].Content.(*mcp.TextContent).Text
	if !strings.Contains(msg, `matching "web"`) || !strings.Contains(msg, "recent_changes") || !strings.Contains(msg, "crash-looping") {
		t.Fatalf("prompt text = %s", msg)
	}
}
