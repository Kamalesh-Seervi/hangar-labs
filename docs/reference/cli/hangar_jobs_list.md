## hangar jobs list

List recent jobs, newest first

```
hangar jobs list [flags]
```

### Options

```
  -h, --help            help for list
      --kind string     filter by job kind
      --limit int       maximum number of jobs to show (default 20)
      --status string   filter by status (pending, running, succeeded, failed, canceled, interrupted)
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

* [hangar jobs](hangar_jobs.md)	 - List, follow and cancel background jobs

