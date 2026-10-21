## hangar notify add

Add or update a notification channel

```
hangar notify add NAME [flags]
```

### Options

```
      --events strings        events to send (default all): opened, escalated, resolved, rca, approval
  -h, --help                  help for add
      --min-severity string   least severe problem to send: info, warning (default) or critical
      --targets strings       only these labs or attached clusters, by name (default all)
      --type string           channel type: slack, teams, googlechat, discord, webhook, desktop
      --url-ref string        webhook URL reference: keychain:NAME or env:VAR (default: keychain:notify-NAME, set by 'hangar notify login')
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

