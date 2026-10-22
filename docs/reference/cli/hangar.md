## hangar

A flight simulator for DevOps

### Synopsis

hangar spins up a production-style DevOps lab on your laptop: an
OpenShift-like platform, GitOps, observability, GCP emulation and IaC. Its
AIOps copilot finds root causes, and flight-sim drills train you on realistic
failures.

Exit codes:
  0    success
  1    error
  2    usage error
  3    precondition failed (try 'hangar doctor')
  4    changes or drift detected
  130  interrupted

### Options

```
      --config string   path to the global config file (default $XDG_CONFIG_HOME/hangar/config.yaml)
  -h, --help            help for hangar
      --lab string      lab to operate on (env HANGAR_LAB)
      --no-color        disable colored output (also honors NO_COLOR)
  -o, --output string   output format: table, json or yaml (default "table")
  -v, --verbose count   increase log verbosity (-v debug, -vv trace)
  -y, --yes             assume yes for confirmation prompts
```

### SEE ALSO

* [hangar ai](hangar_ai.md)	 - Configure AI providers for investigations and questions
* [hangar approvals](hangar_approvals.md)	 - List changes proposed by the AI agent
* [hangar approve](hangar_approve.md)	 - Review and apply a change proposed by the AI agent
* [hangar ask](hangar_ask.md)	 - Ask the AI agent about the lab or an attached cluster
* [hangar attach](hangar_attach.md)	 - Attach an existing cluster for read-only AIOps
* [hangar audit](hangar_audit.md)	 - Show the audit log of AI tool calls and approvals
* [hangar cloudrun](hangar_cloudrun.md)	 - Run Cloud Run services in the lab (Knative Serving)
* [hangar completion](hangar_completion.md)	 - Generate the autocompletion script for the specified shell
* [hangar config](hangar_config.md)	 - Inspect hangar's global configuration
* [hangar creds](hangar_creds.md)	 - Show the login for a lab endpoint
* [hangar daemon](hangar_daemon.md)	 - Run hangar's server in the background (launchd or systemd)
* [hangar deny](hangar_deny.md)	 - Reject a change proposed by the AI agent
* [hangar destroy](hangar_destroy.md)	 - Delete the lab's cluster and data
* [hangar detach](hangar_detach.md)	 - Forget an attached cluster
* [hangar doctor](hangar_doctor.md)	 - Check that this machine can run hangar labs
* [hangar down](hangar_down.md)	 - Stop the lab's cluster to free CPU and memory (data is kept)
* [hangar gcp](hangar_gcp.md)	 - Use the gcp profile's Pub/Sub, Firestore, Spanner, Cloud Storage and BigQuery emulators
* [hangar git](hangar_git.md)	 - Connect GitHub or GitHub Enterprise Server for GitOps labs and the AI agent
* [hangar iac](hangar_iac.md)	 - Infrastructure as code against the lab (OpenTofu, Terraform)
* [hangar init](hangar_init.md)	 - Create a hangar.yaml lab blueprint
* [hangar investigate](hangar_investigate.md)	 - Find a problem's root cause with the AI agent
* [hangar jobs](hangar_jobs.md)	 - List, follow and cancel background jobs
* [hangar ls](hangar_ls.md)	 - List labs
* [hangar mcp](hangar_mcp.md)	 - Serve hangar's AIOps tools to MCP clients over stdio
* [hangar module](hangar_module.md)	 - Browse the module catalog
* [hangar notify](hangar_notify.md)	 - Send problem notifications to Slack, Teams, Google Chat, Discord or the desktop
* [hangar open](hangar_open.md)	 - Open a lab endpoint (grafana, argocd, ...) in the browser
* [hangar plan](hangar_plan.md)	 - Show what 'hangar up' would change
* [hangar problems](hangar_problems.md)	 - Detect and list problems in the lab or an attached cluster
* [hangar profile](hangar_profile.md)	 - Browse module profiles
* [hangar resume](hangar_resume.md)	 - Start a stopped lab
* [hangar status](hangar_status.md)	 - Show a lab's cluster, modules and endpoints
* [hangar targets](hangar_targets.md)	 - List attached clusters (read-only AIOps targets)
* [hangar trust](hangar_trust.md)	 - Trust the hangar CA so lab URLs open without certificate warnings
* [hangar ui](hangar_ui.md)	 - Open the web dashboard
* [hangar up](hangar_up.md)	 - Create or update the lab described by hangar.yaml
* [hangar version](hangar_version.md)	 - Print version information

