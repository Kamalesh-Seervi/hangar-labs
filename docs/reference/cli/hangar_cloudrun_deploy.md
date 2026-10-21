## hangar cloudrun deploy

Deploy a service from flags or Cloud Run YAML

```
hangar cloudrun deploy [NAME] [flags]
```

### Options

```
      --args stringArray    container argument (repeatable)
      --concurrency int     maximum concurrent requests per instance
      --cpu string          CPU limit, e.g. 1 or 500m
      --env stringArray     environment variable NAME=VALUE (repeatable)
  -f, --file string         Cloud Run or Knative service YAML ('-' for standard input)
  -h, --help                help for deploy
      --image string        container image (with -f, replaces the first container's image)
      --max-instances int   maximum instances (0: no limit)
      --memory string       memory limit, e.g. 512Mi
      --min-instances int   instances kept running (0 scales to zero)
      --namespace string    namespace (default cloudrun)
      --no-wait             return once applied, without waiting for the service to be ready
      --port int            container port requests go to (default 8080)
      --timeout duration    how long to wait for the service to be ready (default 5m0s)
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

* [hangar cloudrun](hangar_cloudrun.md)	 - Run Cloud Run services in the lab (Knative Serving)

