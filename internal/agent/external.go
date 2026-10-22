package agent

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/llm"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/mcphub"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/redact"
)

// ExternalCaller calls the tools of external MCP servers; *mcphub.Hub
// implements it.
type ExternalCaller interface {
	Call(ctx context.Context, server, tool string, args json.RawMessage) (text string, isError bool, err error)
}

// Limits for external tools.
const (
	// maxToolName is the longest tool name model APIs accept.
	maxToolName = 64
	// maxExternalDescription keeps a server's tool descriptions from
	// crowding the model's context.
	maxExternalDescription = 1024
)

// ExternalToolName is the registry name of a tool of an external MCP
// server: "<server>__<tool>", with characters model APIs reject replaced
// by "_" and at most 64 characters. A name that had to change ends with a
// short hash of the original, so names stay unique and stable.
func ExternalToolName(server, tool string) string {
	raw := server + "__" + tool
	clean := strings.Map(func(r rune) rune {
		if r == '_' || r == '-' || ('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z') || ('0' <= r && r <= '9') {
			return r
		}
		return '_'
	}, raw)
	if clean == raw && len(clean) <= maxToolName {
		return clean
	}
	sum := sha256.Sum256([]byte(raw))
	suffix := "_" + hex.EncodeToString(sum[:4])
	return clean[:min(len(clean), maxToolName-len(suffix))] + suffix
}

// ExternalToolServer returns the server an external tool name belongs to.
// Server names hold no underscores, so the name before the first "__" is
// the server's (unless the name was shortened into it).
func ExternalToolServer(name string) (server string, ok bool) {
	server, _, ok = strings.Cut(name, "__")
	return server, ok && server != ""
}

// AddExternalTools registers the allowed tools of an external MCP server,
// named by ExternalToolName, and returns their names. Read-only tools run
// directly. The others can change anything the server reaches, so like
// hangar's own change tools they only file proposals that a person
// approves, and they are registered only in registries that allow changes
// (labs). Calls go through Call and ApplyApproved like any tool's, so their
// output is redacted, truncated, framed as untrusted data and audited.
// timeout bounds each call (the server's timeout).
func (r *Registry) AddExternalTools(caller ExternalCaller, server string, tools []mcphub.ToolInfo, timeout time.Duration) []string {
	var added []string
	for _, info := range tools {
		if !info.Allowed || (!info.ReadOnly && !r.writes) {
			continue
		}
		name := ExternalToolName(server, info.Name)
		if _, exists := r.tools[name]; exists {
			continue
		}
		r.add(externalTool(caller, server, name, info, timeout))
		added = append(added, name)
	}
	return added
}

func externalTool(caller ExternalCaller, server, name string, info mcphub.ToolInfo, timeout time.Duration) *Tool {
	t := &Tool{
		Name:        name,
		Description: "[external MCP server " + server + "] " + truncateString(cmp.Or(strings.TrimSpace(info.Description), info.Title, info.Name), maxExternalDescription),
		Parameters:  externalSchema(info.InputSchema),
		Timeout:     timeout,
	}
	call := func(ctx context.Context, env *Env, args json.RawMessage) (string, error) {
		text, isError, err := caller.Call(ctx, server, info.Name, args)
		if err != nil {
			return "", err
		}
		if isError {
			// Redacted here too: the audit log records error details.
			return "", fmt.Errorf("%s on MCP server %s failed: %s", info.Name, server, redactFor(env, text))
		}
		return text, nil
	}
	if info.ReadOnly {
		t.Run = call
		return t
	}
	t.Write = true
	t.Plan = func(_ context.Context, _ *Env, args json.RawMessage) (*Proposal, error) {
		return &Proposal{
			Summary:  fmt.Sprintf("Call %s on MCP server %s", info.Name, server),
			Diff:     prettyJSON(args),
			Rollback: "Depends on the external tool; check the server's documentation before approving.",
		}, nil
	}
	t.Apply = func(ctx context.Context, env *Env, args json.RawMessage) (string, error) {
		out, err := call(ctx, env, args)
		return redactFor(env, out), err
	}
	return t
}

// externalSchema adapts a server's input schema for model APIs: an object
// with properties, and required names as strings, which the registry
// checks before calling the server.
func externalSchema(in map[string]any) map[string]any {
	out := maps.Clone(in)
	if out == nil {
		out = map[string]any{}
	}
	out["type"] = "object"
	if _, ok := out["properties"].(map[string]any); !ok {
		out["properties"] = map[string]any{}
	}
	if req, ok := out["required"].([]any); ok {
		names := make([]string, 0, len(req))
		for _, v := range req {
			if s, ok := v.(string); ok {
				names = append(names, s)
			}
		}
		out["required"] = names
	}
	return out
}

func prettyJSON(raw json.RawMessage) string {
	var buf bytes.Buffer
	if err := json.Indent(&buf, llm.ArgumentsObject(raw), "", "  "); err != nil {
		return string(raw)
	}
	return buf.String()
}

func redactFor(env *Env, s string) string {
	if env != nil && env.Redactor != nil {
		return env.Redactor.Redact(s)
	}
	return redact.String(s)
}
