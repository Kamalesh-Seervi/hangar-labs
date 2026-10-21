## hangar iac init

Write an OpenTofu/Terraform project for the lab

```
hangar iac init [DIR] [flags]
```

### Examples

```
  hangar iac init infra
  cd infra && tofu init && tofu apply
```

### Options

```
      --force         overwrite existing files
  -h, --help          help for init
      --name string   project name: names its namespace and state (default: the directory name)
      --tool string   tofu or terraform (default: whichever is installed, preferring tofu)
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

