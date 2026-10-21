## hangar mcp config

Show (or write) the MCP configuration for a client

```
hangar mcp config [flags]
```

### Examples

```
  hangar mcp config --client vscode            # print the snippet and where it goes
  hangar mcp config --client claude --write    # merge it into Claude's config
```

### Options

```
      --client string   vscode, claude, cursor or copilot (default "vscode")
  -h, --help            help for config
      --name string     server name in the client's configuration (default "hangar")
      --target string   serve an attached cluster instead of the lab
      --write           merge the entry into the client's configuration file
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

