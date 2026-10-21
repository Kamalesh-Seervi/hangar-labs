## hangar investigate

Find a problem's root cause with the AI agent

### Synopsis

Investigate a problem with an AI agent that uses read-only tools (describe,
logs, events, recent changes, topology, PromQL, LogQL, runbooks) and writes a
root-cause report. Every claim cites the tool calls behind it, and hangar
checks the citations.

In labs the agent may propose fixes (rollback, patch, scale, restart); they
are applied only when you approve them with 'hangar approve'. Attached
clusters are strictly read-only.

```
hangar investigate ID [flags]
```

### Options

```
      --export string     also write the report as a Markdown postmortem to this file
  -h, --help              help for investigate
      --max-steps int     maximum model calls (default 14)
      --provider string   AI provider (default: the configured default)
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

