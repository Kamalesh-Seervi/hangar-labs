## hangar daemon run

Run the server in the foreground (what the service runs)

```
hangar daemon run [flags]
```

### Options

```
      --addr string              loopback address to listen on (default from config ui.address)
  -h, --help                     help for run
      --pprof                    serve Go profiling endpoints under /debug/pprof/
      --scan-interval duration   how often to scan running labs for problems (0 disables) (default 1m0s)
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

