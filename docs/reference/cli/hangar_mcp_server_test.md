## hangar mcp server test

Connect to external MCP servers and list their tools

### Synopsis

Connect to one external MCP server, or to all (disabled ones too), list its
tools and disconnect, reporting how long that took.

```
hangar mcp server test [NAME] [flags]
```

### Options

```
  -h, --help   help for test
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

