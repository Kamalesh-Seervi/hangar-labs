## hangar git test

Check a GitHub token and its access to repositories

### Synopsis

Sign in to a GitHub host and check what the token may do with repositories:
read them (Argo CD, the agent) and push to them (pull requests). With --lab
the repositories come from the lab's blueprint.

```
hangar git test [HOST] [flags]
```

### Examples

```
  hangar git test
  hangar git test --repo acme/platform-config --repo acme/apps
  hangar git test --lab shop
```

### Options

```
  -h, --help               help for test
      --repo stringArray   repository to check, owner/name or a URL (repeatable)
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

