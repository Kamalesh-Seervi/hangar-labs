## hangar trust

Trust the hangar CA so lab URLs open without certificate warnings

### Synopsis

Add hangar's local certificate authority to the operating system trust
store (on macOS, the login keychain; macOS asks you to confirm).

The CA is name-constrained: it can only sign certificates for reserved
development domains (localhost, test, internal, home.arpa, sslip.io, nip.io) and
loopback addresses, so trusting it cannot expose you to impersonation of
real websites.

```
hangar trust [flags]
```

### Options

```
  -h, --help        help for trust
      --uninstall   remove the CA from the trust store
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

