## hangar attach

Attach an existing cluster for read-only AIOps

### Synopsis

Attach a cluster from your kubeconfig so 'hangar problems', 'investigate' and
'ask' can work on it. hangar never changes attached clusters: writes,
exec, attach and kubelet proxying are refused in its HTTP transport, and the
agent gets no change tools.

The data policy controls which AI providers may see the cluster's data:
local-only (default; e.g. Ollama), redacted-cloud (cloud models, with emails
and IPs pseudonymized on top of secret redaction) or cloud.

```
hangar attach NAME [flags]
```

### Options

```
      --context string       kubeconfig context (required)
      --data-policy string   local-only, redacted-cloud or cloud (default "local-only")
  -h, --help                 help for attach
      --kubeconfig string    kubeconfig file (default: $KUBECONFIG or ~/.kube/config)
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

