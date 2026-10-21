## hangar mcp server login

Store an external MCP server's credential in the OS keychain

### Synopsis

Store a credential in the OS keychain (as mcp-NAME-KEY) and point the server's
environment variable (stdio servers) or header (HTTP servers) at it. The
value is read from the terminal without echo, or from standard input.

A header's value is sent as is: give the whole value, such as "Bearer TOKEN",
or just the token with --bearer.

```
hangar mcp server login NAME (--env VAR | --header NAME) [flags]
```

### Examples

```
  hangar mcp server login github --env GITHUB_PERSONAL_ACCESS_TOKEN
  hangar mcp server login docs --header Authorization --bearer
  echo "$DOCS_TOKEN" | hangar mcp server login docs --header X-Api-Key
```

### Options

```
      --bearer          read only the token and send 'Bearer TOKEN' in the header
      --env string      environment variable the stdio server reads the credential from
      --header string   header the HTTP server reads the credential from, such as Authorization
  -h, --help            help for login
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

