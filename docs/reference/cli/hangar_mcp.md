## hangar mcp

Serve hangar's AIOps tools to MCP clients over stdio

### Synopsis

Serve hangar's tools, problems, runbooks and investigation prompts over the
Model Context Protocol (stdio), for VS Code Copilot, Claude, Cursor or the
Copilot CLI. Configure a client with 'hangar mcp config --client NAME'.

MCP clients follow the same rules as hangar's own agent: output is redacted
and audited, attached clusters are read-only, and lab changes wait for
'hangar approve'. Targets with a local-only data policy are not served,
because MCP clients usually send data to cloud models.

```
hangar mcp [flags]
```

### Options

```
  -h, --help            help for mcp
      --target string   attached cluster to serve instead of the lab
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

* [hangar](hangar.md)	 - A flight simulator for DevOps
* [hangar mcp config](hangar_mcp_config.md)	 - Show (or write) the MCP configuration for a client
* [hangar mcp server](hangar_mcp_server.md)	 - Give hangar's AI agent the tools of external MCP servers

