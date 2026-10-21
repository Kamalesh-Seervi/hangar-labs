## hangar up

Create or update the lab described by hangar.yaml

### Synopsis

Create the lab's cluster if needed, start image caches, then install,
upgrade or remove modules so the lab matches the blueprint. Safe to re-run:
unchanged modules are skipped and failed ones are retried.

```
hangar up [flags]
```

### Options

```
  -f, --file string   lab blueprint (default "hangar.yaml")
      --force         skip the memory capacity check
  -h, --help          help for up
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

