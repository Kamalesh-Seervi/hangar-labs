package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMergeMCPConfig(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "sub", "mcp.json")
	entry := map[string]any{"command": "/usr/local/bin/hangar", "args": []string{"mcp"}}
	if err := MergeMCPConfig(file, "mcpServers", "hangar", entry); err != nil {
		t.Fatal(err)
	}
	// Existing servers and settings survive; a backup is kept.
	if err := os.WriteFile(file, []byte(`{"theme":"dark","mcpServers":{"other":{"command":"x"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := MergeMCPConfig(file, "mcpServers", "hangar", entry); err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	data, _ := os.ReadFile(file)
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	servers := doc["mcpServers"].(map[string]any)
	if doc["theme"] != "dark" || servers["other"] == nil || servers["hangar"] == nil {
		t.Fatalf("merged = %s", data)
	}
	if bak, _ := os.ReadFile(file + ".bak"); !strings.Contains(string(bak), "other") {
		t.Fatalf("backup = %s", bak)
	}
	if err := os.WriteFile(file, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := MergeMCPConfig(file, "mcpServers", "hangar", entry); err == nil {
		t.Fatal("invalid JSON must not be overwritten")
	}
}

func TestMCPClientConfigStatus(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	c, err := NewMCPClientConfig("cursor", "", home, "/usr/local/bin/hangar", []string{"mcp", "--lab", "dev"}, map[string]string{"HANGAR_HOME": "/tmp/h"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "hangar" || c.File != filepath.Join(home, ".cursor", "mcp.json") || !strings.Contains(c.Snippet(), `"mcpServers"`) {
		t.Fatalf("config = %+v", c)
	}
	if st, err := c.Status(); err != nil || st != MCPClientMissing {
		t.Fatalf("status before writing = %q, %v", st, err)
	}
	if err := c.Write(); err != nil {
		t.Fatal(err)
	}
	if st, err := c.Status(); err != nil || st != MCPClientCurrent {
		t.Fatalf("status after writing = %q, %v", st, err)
	}
	other, _ := NewMCPClientConfig("cursor", "", home, "/usr/local/bin/hangar", []string{"mcp", "--lab", "prod"}, nil)
	if st, err := other.Status(); err != nil || st != MCPClientDifferent {
		t.Fatalf("status of another lab = %q, %v", st, err)
	}
	if _, err := NewMCPClientConfig("emacs", "", home, "hangar", nil, nil); err == nil {
		t.Fatal("unknown client must fail")
	}
}
