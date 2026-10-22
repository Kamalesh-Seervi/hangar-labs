## hangar init

Create a hangar.yaml lab blueprint

### Synopsis

Create a lab blueprint. On an interactive terminal hangar asks for the lab
name, provider and profiles; otherwise (or with --yes, or when flags are
given) it uses flags and defaults.

```
hangar init [flags]
```

### Examples

```
  hangar init
  hangar init --name work-like --profiles gitops,observability --workers 2
  hangar init --git github --git-repo acme/platform-config   # Argo CD reads GitHub; no Gitea
  hangar init --yes   # accept all defaults
```

### Options

```
  -f, --file string            blueprint file to write (default "hangar.yaml")
      --force                  overwrite an existing blueprint
      --git string             where Argo CD reads repositories from: gitea (in the lab, the default) or github
      --git-repo stringArray   GitHub repository for Argo CD, owner/name (repeatable; implies --git github)
      --git-url string         GitHub Enterprise Server URL, with --git github (default https://github.com)
  -h, --help                   help for init
      --name string            lab name (default: derived from the current directory)
      --profiles strings       profiles to install on top of the base platform (default [gitops,observability])
      --provider string        cluster provider: kind or crc (default "kind")
      --workers int            number of worker nodes (default 1)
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

