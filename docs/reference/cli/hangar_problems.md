## hangar problems

Detect and list problems in the lab or an attached cluster

### Synopsis

Scan the cluster with hangar's detection rules (no AI needed) and list
the problems found: crash loops, OOM kills, image pull failures, unschedulable
pods, Services without endpoints, failing routes, certificates and Argo CD
applications, and more. Findings about one workload are grouped into one
problem; problems resolve automatically when the findings disappear.

```
hangar problems [flags]
```

### Options

```
      --all             include resolved and closed problems
  -h, --help            help for problems
      --no-scan         list stored problems without scanning
      --target string   attached cluster to scan instead of the lab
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
* [hangar problems close](hangar_problems_close.md)	 - Close a problem
* [hangar problems show](hangar_problems_show.md)	 - Show a problem's findings, evidence and analyses

