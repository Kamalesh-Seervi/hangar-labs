package views

import "time"

// MCPView is the MCP page.
type MCPView struct {
	Tab      string // servers, clients, tools, activity
	Servers  []MCPServerRow
	Clients  []MCPClientView
	Tools    []MCPToolRow
	Activity []AuditRow
	// Serve is the target the client entries serve ("lab/NAME" or
	// "cluster/NAME"); Targets are the choices.
	Serve   string
	Targets []TargetOption
	Command string // the hangar binary clients start
}

// MCPServerRow is an external MCP server.
type MCPServerRow struct {
	Name, Transport, Endpoint, Targets, Timeout string
	Local, Disabled                             bool
	State, LastError, Latency, ServerInfo       string
	Tools, Allowed, ReadOnly                    int
	LastUsed                                    time.Time
	Secrets                                     []KV // env or header name -> reference
}

// MCPClientView is an MCP client hangar can configure.
type MCPClientView struct {
	ID, Title, File, Snippet string
	Status                   string // missing, current, different
	Error                    string
}

// MCPToolRow is one of hangar's own tools.
type MCPToolRow struct {
	Name, Description string
	Write             bool
}

// MCPServerForm adds or edits an external MCP server.
type MCPServerForm struct {
	Edit                                                   bool
	Name, Transport, Command, Args, Dir, URL, Env, Headers string
	Timeout, Allow, Deny, ReadOnly                         string
	Targets, AllTargets                                    []string
	Local, Disabled                                        bool
	Error                                                  string
	Hints                                                  []string
	// Note explains a preset's remaining setup, such as which secret to set.
	Note string
}

// MCPToolsView lists an external server's tools.
type MCPToolsView struct {
	Server string
	Tools  []MCPExternalTool
	Error  string
	Hints  []string
}

// MCPExternalTool is one tool of an external server.
type MCPExternalTool struct {
	// AgentName is the tool's name for the agent: SERVER__NAME.
	Name, AgentName, Title, Description string
	ReadOnly, Destructive, Allowed      bool
}

// MCPSecretForm stores a server credential in the keychain.
type MCPSecretForm struct {
	Server, Kind, Key string
	HTTP              bool
}
