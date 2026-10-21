## hangar notify

Send problem notifications to Slack, Teams, Google Chat, Discord or the desktop

### Synopsis

Tell people when problems open, escalate or resolve, when an AI analysis
finishes and when a fix waits for approval.

Channel types:
  slack        Slack incoming webhook
  teams        Microsoft Teams workflow ("Post to a channel when a webhook
               request is received") or a legacy incoming webhook
  googlechat   Google Chat space webhook
  discord      Discord channel webhook
  webhook      any HTTPS endpoint; the event is posted as JSON
  desktop      a notification on this machine (macOS, or notify-send on Linux)

Webhook URLs are credentials: 'hangar notify login' stores them in the OS
keychain, and the config file only references them.

### Examples

```
  hangar notify add team --type slack --min-severity critical
  hangar notify login team             # paste the webhook URL
  hangar notify add laptop --type desktop
  hangar notify test
```

### Options

```
  -h, --help   help for notify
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
* [hangar notify add](hangar_notify_add.md)	 - Add or update a notification channel
* [hangar notify list](hangar_notify_list.md)	 - List notification channels
* [hangar notify login](hangar_notify_login.md)	 - Store a channel's webhook URL in the OS keychain
* [hangar notify remove](hangar_notify_remove.md)	 - Remove a notification channel and its stored webhook URL
* [hangar notify test](hangar_notify_test.md)	 - Send a test notification to one channel or all

