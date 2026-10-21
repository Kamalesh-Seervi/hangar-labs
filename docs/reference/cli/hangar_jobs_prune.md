## hangar jobs prune

Delete finished jobs older than a given age

```
hangar jobs prune [flags]
```

### Options

```
  -h, --help                  help for prune
      --older-than duration   minimum age of jobs to delete (default 720h0m0s)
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

