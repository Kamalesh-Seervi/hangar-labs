## hangar mcp server tools

List an external MCP server's tools and how the agent may use them

### Synopsis

List an external MCP server's tools: whether the agent may use each one
(tools.allow and tools.deny), and whether it runs directly (read-only) or
only after a person approves it.

```
hangar mcp server tools NAME [flags]
```

### Options

```
  -h, --help   help for tools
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

* [hangar mcp server](hangar_mcp_server.md)	 - Give hangar's AI agent the tools of external MCP servers

