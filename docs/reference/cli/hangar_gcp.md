## hangar gcp

Use the gcp profile's Pub/Sub, Firestore, Spanner, Cloud Storage and BigQuery emulators

### Synopsis

Point Google Cloud client libraries at the gcp profile's emulators.

Workloads in the lab use the in-cluster addresses ('hangar gcp env'). From
this machine, run 'hangar gcp forward' and use the local addresses it
prints ('hangar gcp env --local' prints the default ones). Cloud Storage,
Pub/Sub and BigQuery also answer over HTTPS through the lab gateway, e.g.
https://storage.<lab domain>:<port>.

### Examples

```
  hangar gcp forward                      # in one terminal
  eval "$(hangar gcp env --local)"        # in another
  gcloud pubsub topics list --project hangar-lab
```

### Options

```
  -h, --help   help for gcp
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
* [hangar gcp env](hangar_gcp_env.md)	 - Print the variables that point client libraries at the emulators
* [hangar gcp forward](hangar_gcp_forward.md)	 - Forward the emulators to this machine until interrupted

