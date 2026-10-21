## hangar config view

Print the effective configuration (file, then HANGAR_* overrides)

```
hangar config view [flags]
```

### Options

```
  -h, --help   help for view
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

* [hangar config](hangar_config.md)	 - Inspect hangar's global configuration

