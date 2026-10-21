## hangar config

Inspect hangar's global configuration

### Options

```
  -h, --help   help for config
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
* [hangar config paths](hangar_config_paths.md)	 - Show where hangar keeps configuration, state and caches
* [hangar config validate](hangar_config_validate.md)	 - Validate the configuration file
* [hangar config view](hangar_config_view.md)	 - Print the effective configuration (file, then HANGAR_* overrides)

