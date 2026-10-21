## hangar notify login

Store a channel's webhook URL in the OS keychain

### Synopsis

Store a channel's webhook URL in the OS keychain. The URL is read from the terminal without echo, or from standard input.

```
hangar notify login NAME [flags]
```

### Options

```
  -h, --help   help for login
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

* [hangar notify](hangar_notify.md)	 - Send problem notifications to Slack, Teams, Google Chat, Discord or the desktop

