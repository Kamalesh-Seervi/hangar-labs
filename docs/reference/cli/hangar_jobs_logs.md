## hangar jobs logs

Show a job's event log

```
hangar jobs logs JOB_ID [flags]
```

### Options

```
  -f, --follow   stream new events until the job finishes
  -h, --help     help for logs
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

