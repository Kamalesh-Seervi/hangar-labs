## hangar plan

Show what 'hangar up' would change

### Synopsis

Compare the blueprint with the lab and list the changes 'hangar up' would
make. Nothing is changed. With --detailed-exitcode the command exits with 4
when there are changes (like terraform plan).

```
hangar plan [flags]
```

### Options

```
      --detailed-exitcode   exit with 4 when there are changes
  -f, --file string         lab blueprint (default "hangar.yaml")
  -h, --help                help for plan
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

