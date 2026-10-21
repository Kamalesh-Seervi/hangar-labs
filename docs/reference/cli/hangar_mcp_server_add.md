## hangar mcp server add

Add or update an external MCP server

### Synopsis

Add an external MCP server, or update one: only the flags you give change.

--command makes it a stdio server and --url a Streamable HTTP server
(switching drops the other kind's settings). --env and --header add or
replace values (KEY= removes one); their values are literals or secret
references (keychain:NAME, env:VAR). Store credentials with 'hangar mcp
server login' rather than on the command line.

--allow, --deny and --read-only take path.Match patterns on the server's tool
names, such as 'get_*'. Tools the server annotates as read-only, and those
matching --read-only, run without approval.

```
hangar mcp server add NAME (--command CMD [--arg A]... [--env K=V]... [--dir D] | --url URL [--header K=V]...) [flags]
```

### Examples

```
  hangar mcp server add github --command github-mcp-server --arg stdio --read-only 'get_*' --read-only 'list_*'
  hangar mcp server add docs --url https://mcp.example.com/mcp --header X-Team=platform --targets dev,prod
  hangar mcp server add notes --command /usr/local/bin/notes-mcp --local --targets '*'
  hangar mcp server add github --disabled
```

### Options

```
      --allow stringArray       only allow tools matching this pattern (repeatable)
      --arg stringArray         argument for the command (repeatable, replaces the current arguments)
      --command string          command that starts a stdio server (run directly, never through a shell)
      --deny stringArray        never allow tools matching this pattern (repeatable)
      --dir string              working directory for the command
      --disabled                keep the server configured but unused
      --env stringArray         environment variable KEY=VALUE for the command; VALUE may be keychain:NAME or env:VAR (repeatable)
      --header stringArray      header KEY=VALUE sent to the server; VALUE may be keychain:NAME or env:VAR (repeatable)
  -h, --help                    help for add
      --local                   the stdio server keeps data on this machine (required for local-only clusters)
      --read-only stringArray   treat tools matching this pattern as read-only: they run without approval (repeatable)
      --targets strings         labs and attached clusters that may use the server, or '*' (default: every lab)
      --timeout string          bound on connecting and on each tool call, up to 10m (default 30s)
      --url string              Streamable HTTP endpoint of the server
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

