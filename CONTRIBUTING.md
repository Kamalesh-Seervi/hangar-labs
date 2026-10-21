# Contributing to hangar

Thanks for helping! hangar aims to be the friendliest way to practice
production DevOps on a laptop, and contributions of every size are welcome:
catalog modules, docs, bug reports and Go code.

By participating you agree to follow our [Code of Conduct](CODE_OF_CONDUCT.md).

## Ways to contribute

- **Report a bug**: open an issue with `hangar version`, `hangar doctor`
  output and the failing command run with `-v`.
- **Add or improve a catalog module**: modules are YAML; see
  [Writing a module](#writing-a-module). No Go needed.
- **Improve docs**: fix anything that confused you.
- **Code**: issues labeled `good first issue` are a good start. For larger
  changes, open an issue first so we can agree on the approach.

## Development setup

You need Go (see `go.mod`), `make`, and Docker or Podman for end-to-end
tests.

```sh
make build            # bin/hangar
make test             # unit tests with the race detector, shuffled
make lint             # golangci-lint v2 (same version as CI)
make fmt              # gofumpt + goimports
make generate         # regenerate templ views, the JSON schema and the CLI, catalog and dashboard docs
make check-generated  # what CI runs: generated files must be committed
make e2e              # full lab on a real kind cluster (slow; needs Docker/Podman)
```

Use a throwaway home so development never touches your real labs:

```sh
export HANGAR_HOME=/tmp/hangar-dev
```

### Code layout

[docs/architecture.md](docs/architecture.md) explains how the pieces fit
together.

| Path | What lives there |
|---|---|
| `cmd/hangar` | `main`: signal handling only |
| `internal/cli` | Cobra commands. They are thin: parse input, call services, render output |
| `internal/app` | Service wiring (database, job runner, engine, providers) |
| `internal/engine` | Lab reconciler: plan, DAG apply, repair, lifecycle |
| `internal/module`, `catalog/` | Module and profile types, resolution, rendering; the embedded catalog |
| `internal/provider/kind`, `internal/registry` | Clusters and pull-through caches |
| `internal/kube`, `internal/helmx` | Server-side apply, kstatus waits, read-only transport; Helm SDK wrapper |
| `internal/jobs`, `internal/store`, `internal/bus` | Persistent jobs and events (SQLite WAL), in-process pub/sub |
| `internal/web`, `internal/daemon` | Dashboard (templ + htmx + SSE) and the background service |
| `internal/aiops` | Cluster snapshots, detection rules, change diffs, topology, problems and their lifecycle |
| `internal/agent` | The AI agent: tool registry, Kubernetes and observability tools, approvals, audit, reports, runbooks |
| `internal/llm`, `internal/llm/*` | Provider interface and implementations (Copilot, Anthropic, Gemini, OpenAI-compatible), the scripted test fake |
| `internal/mcpserver`, `internal/redact`, `internal/secrets` | MCP server, secret redaction, keychain access |
| `internal/errdefs` | Error kinds, hints and exit codes |

### Conventions

- **Errors** carry a kind and, where useful, a hint telling the user what to
  do next: `errdefs.WithHint(errdefs.Newf(errdefs.KindFailedPrecondition, ...), "run 'hangar doctor'")`.
  Kinds map to exit codes and HTTP statuses.
- **No shelling out through a shell.** Use `execx.Runner`, which takes
  argument lists, and `execx.Fake` in tests.
- **Tests are hermetic.** No network, no container engine, no real home
  directory: use fakes and `t.TempDir()`. Anything that needs a cluster goes
  under `test/e2e` behind the `e2e` build tag.
- **Secrets never touch disk unencrypted or the database.** Derive lab
  passwords with the `password` template function, and redact logs
  (`telemetry` redacts sensitive keys automatically).
- **Web UI**: there is no inline JavaScript or CSS (the CSP forbids it).
  Edit `.templ` files and run `make generate`. A new CLI command needs a
  dashboard page, or an exemption saying why it has none, in
  `internal/web/parity.go`; tests fail until it has one. Controls need
  accessible names, and htmx requests inside a form with `hx-swap="none"`
  need their own `hx-swap` (also checked by tests).
- **Docs**: `docs/reference/cli/`, `docs/reference/catalog.md` and
  `docs/reference/dashboard.md` are generated from the commands, the catalog
  and the dashboard's command map, so run `make generate` after changing
  any of them. Everything else in `docs/` is written by hand: update the
  guide a change affects, and test every example you add on a real lab.

## Writing a module

A module is a directory under `catalog/modules/<name>/` with a `module.yaml`,
plus a values file and manifests. Most modules install one pinned Helm chart:

```yaml
apiVersion: hangar/v1alpha1
kind: Module
metadata:
  name: argocd
  title: Argo CD
  description: Declarative GitOps continuous delivery.
  category: gitops                       # gitops, observability, networking, security, demo, ...
  equivalents: {openshift: Red Hat OpenShift GitOps, gcp: Config Sync}
  docs: https://argo-cd.readthedocs.io/
spec:
  namespace: argocd
  dependsOn: [gateway]                   # installed after these modules
  resources: {cpu: 250m, memory: 640Mi}  # steady-state requests (used for capacity checks)
  helm:
    repo: https://argoproj.github.io/argo-helm   # omit for OCI charts...
    chart: argo-cd                       # ...and use chart: oci://docker.io/envoyproxy/gateway-helm
    version: 10.10.5                     # always pin
    values: values.yaml                  # a template, see below
  manifests:                             # optional extra objects
    - file: extras.yaml                  # template in this directory
      phase: post                        # "pre" = before the chart (e.g. Secrets it references)
  endpoints:                             # published at https://<host>.<lab domain> with TLS
    - name: ui
      title: Argo CD
      host: argocd
      service: argocd-server
      port: 80
      credentials:                       # shown by 'hangar creds' and the dashboard
        username: admin
        secret: argocd-initial-admin-secret
        passwordKey: password
      # when: grafana.enabled            # for a component a chart value can turn off:
      #                                  # no endpoint if a blueprint sets it to false
```

Values and manifest files are Go templates rendered with the lab context:

| Template | Result |
|---|---|
| `{{ .Lab }}`, `{{ .Domain }}`, `{{ .Namespace }}` | lab name, lab domain, module namespace |
| `{{ host "grafana" }}` | `grafana.hangar.localhost` |
| `{{ url "grafana" }}` | `https://grafana.hangar.localhost:8443` |
| `{{ password "grafana-admin" }}` | a stable per-lab password, never stored |
| `{{ if has "loki" }}…{{ end }}` | config that depends on another selected module |
| `{{ range $e := list (dict "name" "a") (dict "name" "b") }}…{{ end }}` | repeat a block (`list` and `dict` as in Helm) |
| `b64enc`, `quote`, `indent`, `toYaml`, `default` | the usual helpers |

To write a literal `{{` (for software that has its own templates, like
Knative's `domain-template`), quote it: `{{ "{{.Name}}" }}`.

Modules without a Helm chart are plain manifests, local files or URLs pinned
by SHA-256. hangar creates the module's namespace first, applies objects in
dependency order (CRDs are established before the resources that use them)
and waits until they are ready.

Checklist for a new module:

1. Pin the chart version and keep requests realistic: hangar refuses to
   start labs that do not fit in the container engine's memory.
2. Don't expose Services directly; publish UIs through `endpoints` so they
   get TLS and a hostname. If a chart value can turn the component off (like
   `grafana.enabled`), set `when` to that value, so a lab that turns it off
   gets no route to a missing Service.
3. Store generated passwords in a Secret rendered with `password`, and point
   `credentials` at it.
4. Add the module to a profile in `catalog/profiles/` if it belongs to one.
5. Run `go test ./catalog/...`; with `HANGAR_TEST_CHARTS=1` it also renders
   every chart with `helm template`. Then try it for real: `hangar up`.

## Writing a runbook

Runbooks live in `internal/agent/runbooks/` as Markdown with a small header.
The agent searches them, the dashboard links them from findings, and MCP
clients read them as resources:

```markdown
---
title: Container crash loop (CrashLoopBackOff)
rules: crashloop
---
Symptoms: ...
Diagnose: ...  (name hangar's tools: describe, logs previous=true, recent_changes)
Fix: ...
Verify: ...
```

`rules` lists the detection rules (see `internal/aiops/detect.go`) the
runbook explains. Keep runbooks short and concrete; they are read by people
and models alike.

## Pull requests

- Keep each PR focused, with tests; `make test lint check-generated` must pass.
- Use [Conventional Commits](https://www.conventionalcommits.org/) in titles
  (`feat(catalog): add tekton module`); release notes are generated from them.
- Sign off your commits (`git commit -s`) to certify the
  [Developer Certificate of Origin](https://developercertificate.org/).

## Reporting security issues

Please don't open public issues for vulnerabilities; see [SECURITY.md](SECURITY.md).
