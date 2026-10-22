## hangar git login

Store a GitHub token in the OS keychain

### Synopsis

Store an access token for a GitHub host (github.com by default, or a GitHub
Enterprise Server) in the OS keychain. The token is read from the terminal
without echo, or from standard input. With --env, hangar reads it from an
environment variable instead and stores nothing.

```
hangar git login [HOST] [flags]
```

### Examples

```
  hangar git login
  gh auth token | hangar git login
  hangar git login github.example.com --env GHE_TOKEN
```

### Options

```
      --env string   read the token from this environment variable instead of the keychain
  -h, --help         help for login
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

* [hangar git](hangar_git.md)	 - Connect GitHub or GitHub Enterprise Server for GitOps labs and the AI agent

