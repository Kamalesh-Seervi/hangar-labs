## hangar iac

Infrastructure as code against the lab (OpenTofu, Terraform)

### Synopsis

Work on infrastructure as code against the lab. 'hangar iac init' writes an
OpenTofu or Terraform project wired to the lab: kubernetes and helm providers
using the lab's kubeconfig, state stored in the lab, and an example that
publishes an app through the lab gateway. The iac profile adds Crossplane.

### Options

```
  -h, --help   help for iac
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
* [hangar iac init](hangar_iac_init.md)	 - Write an OpenTofu/Terraform project for the lab
* [hangar iac plan](hangar_iac_plan.md)	 - Summarize what a plan would change, and drift

