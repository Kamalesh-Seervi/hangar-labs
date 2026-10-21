## hangar ui

Open the web dashboard

### Synopsis

Open the web dashboard. If the background service runs ('hangar daemon
install'), this signs your browser in to it; otherwise the dashboard runs in
this terminal until you press Ctrl-C.

The dashboard listens on loopback only and needs the sign-in link this
command prints or opens.

```
hangar ui [flags]
```

### Options

```
      --addr string              loopback address to listen on (default from config ui.address, 127.0.0.1:4264)
  -h, --help                     help for ui
      --no-open                  do not open a browser
      --pprof                    serve Go profiling endpoints under /debug/pprof/ (signed-in users only)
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

* [hangar](hangar.md)	 - A flight simulator for DevOps

