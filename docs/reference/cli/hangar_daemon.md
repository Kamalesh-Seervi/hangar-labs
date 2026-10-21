## hangar daemon

Run hangar's server in the background (launchd or systemd)

### Synopsis

Manage hangar's background service. It serves the dashboard and runs
lab jobs started from it; installing it starts it at login.

macOS runs it as a launchd agent (logs in the hangar state directory), Linux
as a systemd user service (logs in the journal). Run
'loginctl enable-linger' on Linux servers to keep it running after logout.

### Options

```
  -h, --help   help for daemon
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
* [hangar daemon install](hangar_daemon_install.md)	 - Install and start the background service (re-run after upgrades to refresh it)
* [hangar daemon logs](hangar_daemon_logs.md)	 - Show the background service's logs
* [hangar daemon run](hangar_daemon_run.md)	 - Run the server in the foreground (what the service runs)
* [hangar daemon start](hangar_daemon_start.md)	 - Start the installed background service
* [hangar daemon status](hangar_daemon_status.md)	 - Show the background service and server status
* [hangar daemon stop](hangar_daemon_stop.md)	 - Stop the background service (it starts again at login)
* [hangar daemon uninstall](hangar_daemon_uninstall.md)	 - Stop the background service and remove it

