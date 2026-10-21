## hangar iac plan

Summarize what a plan would change, and drift

### Synopsis

Plan the OpenTofu or Terraform project in DIR (default: the current directory)
and summarize the resources it would change and those changed outside the
tool (drift). Nothing is applied. The summary names attributes but never
shows their values, since plans can contain secrets.

--refresh-only checks drift alone. --exit-code exits 4 when there are changes,
for scripts and CI.

```
hangar iac plan [DIR] [flags]
```

### Examples

```
  hangar iac plan infra
  hangar iac plan --refresh-only --exit-code -o json
```

### Options

```
      --exit-code               exit 4 when there are changes
  -h, --help                    help for plan
      --lock-timeout duration   how long to wait for the state lock (default 30s)
      --refresh-only            only check for drift
      --tool string             tofu or terraform (default: the one that initialized DIR)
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

* [hangar iac](hangar_iac.md)	 - Infrastructure as code against the lab (OpenTofu, Terraform)

