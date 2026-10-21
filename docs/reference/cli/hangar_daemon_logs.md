## hangar daemon logs

Show the background service's logs

```
hangar daemon logs [flags]
```

### Options

```
  -f, --follow      keep printing new lines
  -h, --help        help for logs
  -n, --lines int   number of recent lines to show (default 100)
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

* [hangar daemon](hangar_daemon.md)	 - Run hangar's server in the background (launchd or systemd)

