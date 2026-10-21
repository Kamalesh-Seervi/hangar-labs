# Notifications

hangar can tell you about problems where you already look: Slack, Microsoft
Teams, Google Chat, Discord, any webhook, or desktop notifications.

```sh
hangar notify add team --type slack --min-severity critical
hangar notify login team             # paste the webhook URL; it goes to the OS keychain
hangar notify add laptop --type desktop --events opened,approval
hangar notify list
hangar notify test                   # send a test message to every channel (or: hangar notify test team)
hangar notify remove laptop
```

Notifications are sent by whatever scans: the background service
(`hangar daemon install`), `hangar ui`, or a `hangar problems` you run.

## Events

| Event | Sent when |
|---|---|
| `opened` | A problem opens, or comes back |
| `escalated` | A problem goes from warning to critical |
| `resolved` | A problem's findings disappear |
| `rca` | An investigation finishes |
| `approval` | A fix proposed by the agent waits for approval |

Each message links to the dashboard and gives the next command, such as
`hangar investigate 7x2k9q1m`. A burst of problems from one target arrives as
one digest rather than a flood. A failing channel is logged and never holds
up a scan.

## Filters

| Flag | Effect |
|---|---|
| `--events opened,resolved` | Only these events (default: all) |
| `--min-severity critical` | Only problems at least this severe: `info`, `warning` (default) or `critical` |
| `--targets prod,dev` | Only these labs and attached clusters (default: all) |

## Channel types

| Type | Webhook |
|---|---|
| `slack` | An incoming webhook URL (`https://hooks.slack.com/services/…`) |
| `teams` | A Teams workflow or incoming webhook URL |
| `googlechat` | A Google Chat space webhook URL |
| `discord` | A Discord channel webhook URL |
| `webhook` | Any HTTPS endpoint; it receives the event as JSON |
| `desktop` | None: macOS Notification Center (osascript) or `notify-send` on Linux |

Webhook URLs are credentials: `hangar notify login` stores them in the OS
keychain (entry `notify-NAME`), or `--url-ref env:VAR` reads one from the
environment. They must use HTTPS (plain HTTP is accepted only on loopback,
for testing) and are removed from every error message and log line.

The configuration file keeps only the reference; see
[Configuration](../configuration.md#notifychannels).
