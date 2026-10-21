package mcphub

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/config"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/redact"
)

// Limits on what a server sends.
const (
	maxTools       = 500
	maxResultBytes = 1 << 20
)

// Allowed reports whether a server's allow and deny patterns let the agent
// use a tool.
func Allowed(cfg config.MCPToolsConfig, tool string) bool {
	return (len(cfg.Allow) == 0 || matchAny(cfg.Allow, tool)) && !matchAny(cfg.Deny, tool)
}

func readOnly(cfg config.MCPToolsConfig, t *mcp.Tool) bool {
	return (t.Annotations != nil && t.Annotations.ReadOnlyHint) || matchAny(cfg.ReadOnly, t.Name)
}

func matchAny(patterns []string, name string) bool {
	for _, p := range patterns {
		if ok, _ := path.Match(p, name); ok {
			return true
		}
	}
	return false
}

// listTools lists every tool of a session (up to maxTools), without
// duplicates.
func listTools(ctx context.Context, cs *mcp.ClientSession) ([]*mcp.Tool, error) {
	if r := cs.InitializeResult(); r != nil && r.Capabilities != nil && r.Capabilities.Tools == nil {
		return nil, nil // the server offers no tools
	}
	seen := map[string]bool{}
	var tools []*mcp.Tool
	for t, err := range cs.Tools(ctx, nil) {
		if err != nil {
			return nil, err
		}
		if t == nil || t.Name == "" || seen[t.Name] {
			continue
		}
		seen[t.Name] = true
		tools = append(tools, t)
		if len(tools) == maxTools {
			break
		}
	}
	return tools, nil
}

// toolInfos describes tools for callers, who own the result.
func toolInfos(cfg config.MCPToolsConfig, tools []*mcp.Tool) []ToolInfo {
	out := make([]ToolInfo, 0, len(tools))
	for _, t := range tools {
		info := ToolInfo{
			Name: t.Name, Title: t.Title, Description: t.Description, InputSchema: schemaMap(t.InputSchema),
			ReadOnly: readOnly(cfg, t), Allowed: Allowed(cfg, t.Name),
		}
		if a := t.Annotations; a != nil && info.Title == "" {
			info.Title = a.Title
		}
		info.Destructive = !info.ReadOnly && (t.Annotations == nil || t.Annotations.DestructiveHint == nil || *t.Annotations.DestructiveHint)
		out = append(out, info)
	}
	slices.SortFunc(out, func(a, b ToolInfo) int { return cmp.Compare(a.Name, b.Name) })
	return out
}

// schemaMap returns a copy of a tool's input schema as a JSON object.
func schemaMap(s any) map[string]any {
	var m map[string]any
	switch v := s.(type) {
	case nil:
	case map[string]any:
		m, _ = cloneJSON(v).(map[string]any)
	default:
		if b, err := json.Marshal(v); err == nil {
			_ = json.Unmarshal(b, &m)
		}
	}
	if m == nil {
		m = map[string]any{"type": "object"}
	}
	return m
}

func cloneJSON(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = cloneJSON(e)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = cloneJSON(e)
		}
		return out
	default:
		return v
	}
}

func cloneConfig(c config.MCPServerConfig) config.MCPServerConfig {
	c.Args = slices.Clone(c.Args)
	c.Env = maps.Clone(c.Env)
	c.Headers = maps.Clone(c.Headers)
	c.Targets = slices.Clone(c.Targets)
	c.Tools.Allow = slices.Clone(c.Tools.Allow)
	c.Tools.Deny = slices.Clone(c.Tools.Deny)
	c.Tools.ReadOnly = slices.Clone(c.Tools.ReadOnly)
	return c
}

// argumentsObject checks that args is a JSON object; empty means {}.
func argumentsObject(args json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage("{}"), nil
	}
	if trimmed[0] != '{' || !json.Valid(trimmed) {
		return nil, errdefs.New(errdefs.KindInvalidArgument, "tool arguments must be a JSON object")
	}
	return json.RawMessage(trimmed), nil
}

// resultText converts a tool result to text for a model: text content as
// is, the text of embedded resources, placeholders for images, audio,
// links and binary resources, and the structured content as JSON when
// there is no text.
func resultText(res *mcp.CallToolResult) string {
	var parts []string
	hasText := false
	for _, c := range res.Content {
		switch c := c.(type) {
		case *mcp.TextContent:
			parts = append(parts, c.Text)
			hasText = true
		case *mcp.ImageContent:
			parts = append(parts, fmt.Sprintf("[image omitted: %s, %d bytes]", cmp.Or(c.MIMEType, "unknown type"), len(c.Data)))
		case *mcp.AudioContent:
			parts = append(parts, fmt.Sprintf("[audio omitted: %s, %d bytes]", cmp.Or(c.MIMEType, "unknown type"), len(c.Data)))
		case *mcp.ResourceLink:
			parts = append(parts, fmt.Sprintf("[resource link: %s %s]", cmp.Or(c.Title, c.Name), c.URI))
		case *mcp.EmbeddedResource:
			switch r := c.Resource; {
			case r == nil:
			case r.Text != "":
				parts = append(parts, fmt.Sprintf("[resource %s]\n%s", r.URI, r.Text))
				hasText = true
			default:
				parts = append(parts, fmt.Sprintf("[resource omitted: %s, %s, %d bytes]", r.URI, cmp.Or(r.MIMEType, "unknown type"), len(r.Blob)))
			}
		default:
			parts = append(parts, "[unsupported content omitted]")
		}
	}
	if !hasText && res.StructuredContent != nil {
		if b, err := json.Marshal(res.StructuredContent); err == nil {
			parts = append(parts, string(b))
		}
	}
	text := strings.Join(parts, "\n")
	if len(text) > maxResultBytes {
		cut := maxResultBytes
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut] + fmt.Sprintf("\n[truncated: %d more bytes]", len(text)-cut)
	}
	if strings.TrimSpace(text) == "" {
		return "(the tool returned no content)"
	}
	return text
}

// scrubber replaces known secret values in text.
type scrubber struct{ values []string } // longest first

// minSecretLen keeps very short values from mangling unrelated text.
const minSecretLen = 4

var redactedValue = redact.Marker + "]"

func newScrubber(secrets []string) scrubber {
	var vs []string
	add := func(v string) {
		if v = strings.TrimSpace(v); len(v) >= minSecretLen && !slices.Contains(vs, v) {
			vs = append(vs, v)
		}
	}
	for _, s := range secrets {
		add(s)
		// "Bearer TOKEN": the token may also appear on its own.
		if _, token, ok := strings.Cut(strings.TrimSpace(s), " "); ok {
			add(token)
		}
	}
	slices.SortFunc(vs, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	return scrubber{values: vs}
}

// String replaces the secret values in s.
func (sc scrubber) String(s string) string {
	for _, v := range sc.values {
		s = strings.ReplaceAll(s, v, redactedValue)
	}
	return s
}

// Error also redacts anything else that looks like a credential, for error
// messages and server output.
func (sc scrubber) Error(s string) string { return redact.String(sc.String(s)) }

// sensitiveHeader reports whether a header usually carries a credential.
func sensitiveHeader(name string) bool {
	n := strings.ToLower(name)
	for _, s := range []string{"auth", "token", "key", "secret", "cookie", "password", "session"} {
		if strings.Contains(n, s) {
			return true
		}
	}
	return false
}

// connectError classifies a failed connection attempt; ctx is the
// attempt's context, t its transport (nil if it could not be created).
func (h *Hub) connectError(ctx context.Context, name string, cfg config.MCPServerConfig, scrub scrubber, t mcp.Transport, err error) error {
	where := cfg.Command
	if cfg.URL != "" {
		where = DisplayURL(cfg.URL)
	}
	msg := scrub.Error(err.Error())
	kind, hint := errdefs.KindUnavailable, ""
	var pathErr *fs.PathError
	switch {
	case h.ctx.Err() != nil:
		return errClosed()
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		kind, msg = errdefs.KindDeadlineExceeded, fmt.Sprintf("no answer within %s", cfg.CallTimeout())
		hint = "check that it is an MCP server; raise mcp.servers." + name + ".timeout if it starts slowly (npx may download it first)"
		if cfg.URL != "" {
			hint = "check that the server is up and that url is its MCP endpoint"
		}
	case ctx.Err() != nil:
		return errdefs.Wrap(errdefs.KindCanceled, fmt.Errorf("MCP server %s: connecting: %w", name, ctx.Err()))
	case errors.As(err, &pathErr) && (pathErr.Op == "chdir" || !isDir(cfg.Dir)):
		kind, hint = errdefs.KindNotFound, "mcp.servers."+name+".dir must be an existing directory"
		msg = "cannot run it in " + cfg.Dir + ": " + msg
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		kind = errdefs.KindNotFound
		hint = "install " + cfg.Command + ", or set mcp.servers." + name + ".command to its absolute path (hangar searches its own PATH)"
	case errors.Is(err, fs.ErrPermission):
		kind = errdefs.KindPermissionDenied
	case errdefs.KindOf(err) != errdefs.KindUnknown:
		kind = errdefs.KindOf(err)
	case cfg.URL == "":
		// The command started but stopped, or did not speak MCP.
		kind, hint = errdefs.KindFailedPrecondition, "run the command yourself to see why: it must speak MCP on its standard input and output"
	case strings.Contains(msg, http.StatusText(http.StatusUnauthorized)):
		kind, hint = errdefs.KindUnauthenticated, "store a credential with 'hangar mcp server login "+name+" --header Authorization'"
	case strings.Contains(msg, http.StatusText(http.StatusForbidden)):
		kind, hint = errdefs.KindPermissionDenied, "check the credential's permissions"
	default:
		hint = "check that the server is up and that url is its MCP endpoint"
	}
	text := fmt.Sprintf("MCP server %s: connecting to %s: %s", name, where, msg)
	if tail := stderrTail(t); tail != "" {
		text += "\nserver output:\n" + scrub.Error(tail)
	}
	return errdefs.WithHint(errdefs.New(kind, text), hint)
}

// isDir reports whether dir is empty (unset) or an existing directory.
func isDir(dir string) bool {
	if dir == "" {
		return true
	}
	st, err := os.Stat(dir)
	return err == nil && st.IsDir()
}
