## hangar mcp server

Give hangar's AI agent the tools of external MCP servers

### Synopsis

Connect hangar's AI agent to external MCP servers, such as GitHub, your
documentation or a ticketing system, so that investigations can use their
tools.

hangar starts stdio servers itself (directly, never through a shell) and
reaches Streamable HTTP servers by URL. Tools a server marks read-only, or
that match --read-only, run directly. Every other tool only files a proposal
that a person approves with 'hangar approve', like hangar's own changes, and
only labs get them. Tool output is redacted and treated as untrusted data,
and every call is audited.

A server serves every lab unless --targets says otherwise; attached clusters
must be listed (or "*"), and those with a local-only data policy only use
servers marked --local. Credentials live in the OS keychain ('hangar mcp
server login'); the config file only references them.

### Examples

```
  hangar mcp server add github --command docker --arg run --arg -i --arg --rm \
      --arg -e --arg GITHUB_PERSONAL_ACCESS_TOKEN --arg ghcr.io/github/github-mcp-server
  hangar mcp server login github --env GITHUB_PERSONAL_ACCESS_TOKEN
  hangar mcp server add docs --url https://mcp.example.com/mcp --targets '*' --deny 'delete_*'
  hangar mcp server login docs --header Authorization --bearer
  hangar mcp server test
  hangar mcp server tools github
```

### Options

```
  -h, --help   help for server
```

### Options inherited from parent commands

```
      --config string   path to the global config file (default $XDG_CONFIG_HOME/hangar/config.yaml)
      --lab string      lab to operate on (env HANGAR_LAB)
      --no-color        disable colored output (also honors NO_COLOR)
  -o, --output string   output format: table, json or yaml (default "table")
  -v, --verbose count   increase log verbosity (-v debug, -vv trace)
  -y, --yes             assume yes for confirmation prompts
```

### SEE ALSO

* [hangar mcp](hangar_mcp.md)	 - Serve hangar's AIOps tools to MCP clients over stdio
* [hangar mcp server add](hangar_mcp_server_add.md)	 - Add or update an external MCP server
* [hangar mcp server list](hangar_mcp_server_list.md)	 - List external MCP servers
* [hangar mcp server login](hangar_mcp_server_login.md)	 - Store an external MCP server's credential in the OS keychain
* [hangar mcp server remove](hangar_mcp_server_remove.md)	 - Remove an external MCP server and the credentials hangar stored for it
* [hangar mcp server test](hangar_mcp_server_test.md)	 - Connect to external MCP servers and list their tools
* [hangar mcp server tools](hangar_mcp_server_tools.md)	 - List an external MCP server's tools and how the agent may use them

