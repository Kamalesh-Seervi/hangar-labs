## hangar cloudrun

Run Cloud Run services in the lab (Knative Serving)

### Synopsis

Run Cloud Run services in the lab on Knative Serving, the open API Cloud Run
implements. Needs the gcp profile.

Deploy from flags like 'gcloud run deploy', or from the YAML of an existing
Cloud Run service ('gcloud run services describe NAME --format export'):
GCP-only settings (Cloud SQL, VPC access, Google service accounts, Secret
Manager) are dropped with a note on the local equivalent. Services answer at
https://<service>-<namespace>.<lab domain> and scale to zero when idle.

### Examples

```
  hangar cloudrun deploy hello --image gcr.io/knative-samples/helloworld-go --env TARGET=lab
  gcloud run services describe api --region us-central1 --format export > api.yaml
  hangar cloudrun deploy -f api.yaml --image localhost:5001/api:dev
  curl -k "$(hangar cloudrun url hello)"
```

### Options

```
  -h, --help   help for cloudrun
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
* [hangar cloudrun delete](hangar_cloudrun_delete.md)	 - Delete a service and its revisions
* [hangar cloudrun deploy](hangar_cloudrun_deploy.md)	 - Deploy a service from flags or Cloud Run YAML
* [hangar cloudrun list](hangar_cloudrun_list.md)	 - List services in the lab
* [hangar cloudrun url](hangar_cloudrun_url.md)	 - Print a service's URL

