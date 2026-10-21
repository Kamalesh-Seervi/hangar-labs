## hangar ask

Ask the AI agent about the lab or an attached cluster

```
hangar ask QUESTION [flags]
```

### Examples

```
  hangar ask "why is podinfo slow?"
  hangar ask --target prod "which pods restarted in the last hour?"
```

### Options

```
  -h, --help              help for ask
      --provider string   AI provider (default: the configured default)
      --target string     attached cluster to ask about instead of the lab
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

