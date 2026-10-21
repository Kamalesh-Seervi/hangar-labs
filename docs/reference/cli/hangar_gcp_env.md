## hangar gcp env

Print the variables that point client libraries at the emulators

```
hangar gcp env [flags]
```

### Options

```
  -h, --help    help for env
      --local   addresses on this machine, for use with 'hangar gcp forward'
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

* [hangar gcp](hangar_gcp.md)	 - Use the gcp profile's Pub/Sub, Firestore, Spanner, Cloud Storage and BigQuery emulators

