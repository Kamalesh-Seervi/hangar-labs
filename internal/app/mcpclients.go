package app

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/fsutil"
)

// MCPClientNames are the MCP clients hangar writes configuration for.
var MCPClientNames = []string{"vscode", "claude", "cursor", "copilot"}

// mcpClientSpec describes where a client keeps its MCP configuration.
type mcpClientSpec struct {
	title string
	file  func(home string) string
	key   string // top-level object holding servers
	// entry builds the client's server object.
	entry func(command string, args []string, env map[string]string) map[string]any
}

func userConfigDir(home, mac, linux string) string {
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support", mac)
	}
	return filepath.Join(home, ".config", linux)
}

var mcpClientSpecs = map[string]mcpClientSpec{
	"vscode": {
		title: "VS Code (GitHub Copilot)",
		file: func(home string) string {
			return filepath.Join(userConfigDir(home, "Code", "Code"), "User", "mcp.json")
		},
		key: "servers",
		entry: func(c string, a []string, e map[string]string) map[string]any {
			return withEnv(map[string]any{"type": "stdio", "command": c, "args": a}, e)
		},
	},
	"claude": {
		title: "Claude Desktop",
		file: func(home string) string {
			return filepath.Join(userConfigDir(home, "Claude", "Claude"), "claude_desktop_config.json")
		},
		key: "mcpServers",
		entry: func(c string, a []string, e map[string]string) map[string]any {
			return withEnv(map[string]any{"command": c, "args": a}, e)
		},
	},
	"cursor": {
		title: "Cursor",
		file:  func(home string) string { return filepath.Join(home, ".cursor", "mcp.json") },
		key:   "mcpServers",
		entry: func(c string, a []string, e map[string]string) map[string]any {
			return withEnv(map[string]any{"command": c, "args": a}, e)
		},
	},
	"copilot": {
		title: "GitHub Copilot CLI",
		file:  func(home string) string { return filepath.Join(home, ".copilot", "mcp-config.json") },
		key:   "mcpServers",
		entry: func(c string, a []string, e map[string]string) map[string]any {
			return withEnv(map[string]any{"type": "local", "command": c, "args": a, "tools": []string{"*"}}, e)
		},
	},
}

func withEnv(m map[string]any, env map[string]string) map[string]any {
	if len(env) > 0 {
		m["env"] = env
	}
	return m
}

// MCPClientConfig is the entry that makes an MCP client start hangar's MCP
// server, and where it goes.
type MCPClientConfig struct {
	Client string         `json:"client"`
	Title  string         `json:"title"`
	File   string         `json:"file"`
	Key    string         `json:"key"`
	Name   string         `json:"name"`
	Entry  map[string]any `json:"entry"`
}

// NewMCPClientConfig builds a client's entry for a server called name that
// runs command with args and env; home locates the client's file.
func NewMCPClientConfig(client, name, home, command string, args []string, env map[string]string) (MCPClientConfig, error) {
	spec, ok := mcpClientSpecs[client]
	if !ok {
		return MCPClientConfig{}, errdefs.WithHint(errdefs.Newf(errdefs.KindInvalidArgument, "unknown client %q", client), "use vscode, claude, cursor or copilot")
	}
	if name == "" {
		name = "hangar"
	}
	return MCPClientConfig{Client: client, Title: spec.title, File: spec.file(home), Key: spec.key, Name: name, Entry: spec.entry(command, args, env)}, nil
}

// Snippet is the JSON to merge into File.
func (c MCPClientConfig) Snippet() string {
	b, _ := json.MarshalIndent(map[string]any{c.Key: map[string]any{c.Name: c.Entry}}, "", "  ")
	return string(b)
}

// Client config states, from Status.
const (
	MCPClientMissing   = "missing"   // no entry called Name
	MCPClientCurrent   = "current"   // the entry matches
	MCPClientDifferent = "different" // an entry called Name differs
)

// Status compares File's entry called Name with this one.
func (c MCPClientConfig) Status() (string, error) {
	doc, _, err := readMCPConfig(c.File)
	if err != nil {
		return "", err
	}
	servers, _ := doc[c.Key].(map[string]any)
	have, ok := servers[c.Name]
	if !ok {
		return MCPClientMissing, nil
	}
	// Compare as decoded JSON, the form have is in.
	raw, _ := json.Marshal(c.Entry)
	var want any
	_ = json.Unmarshal(raw, &want)
	if reflect.DeepEqual(have, want) {
		return MCPClientCurrent, nil
	}
	return MCPClientDifferent, nil
}

// Write sets the entry in File, keeping everything else and a backup of
// the previous file (File.bak).
func (c MCPClientConfig) Write() error { return MergeMCPConfig(c.File, c.Key, c.Name, c.Entry) }

// readMCPConfig reads a client's JSON config; a missing file is empty.
func readMCPConfig(file string) (map[string]any, []byte, error) {
	doc := map[string]any{}
	data, err := os.ReadFile(file) //nolint:gosec // a well-known client config path in the user's home
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return doc, nil, nil
	case err != nil:
		return nil, nil, err
	}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &doc); err != nil {
			return nil, nil, errdefs.WithHint(errdefs.Newf(errdefs.KindFailedPrecondition, "%s is not valid JSON: %v", file, err),
				"fix it (comments are not supported), or paste the snippet by hand")
		}
	}
	return doc, data, nil
}

// MergeMCPConfig sets one server in a client's JSON config, keeping
// everything else and a backup of the previous file.
func MergeMCPConfig(file, key, name string, entry map[string]any) error {
	doc, data, err := readMCPConfig(file)
	if err != nil {
		return err
	}
	if data != nil {
		if err := fsutil.WriteFileAtomic(file+".bak", data, 0o600); err != nil {
			return err
		}
	}
	servers, _ := doc[key].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
	}
	servers[name] = entry
	doc[key] = servers
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(file, append(out, '\n'), 0o600)
}
