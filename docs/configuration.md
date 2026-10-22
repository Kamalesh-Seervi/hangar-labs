# Configuration

hangar has two kinds of configuration:

- the **blueprint** (`hangar.yaml`), one per lab, which you keep with your
  project. See the [blueprint reference](blueprint.md).
- the **global configuration** (`config.yaml`), one per user, which holds AI
  providers, notification channels, attached clusters, external MCP servers,
  GitHub hosts and UI settings.

Secrets are never stored in either file. API keys and webhook URLs live in
the OS keychain (macOS Keychain, or the Secret Service on Linux) or come from
environment variables, and the config file only refers to them.

## The global config file

`hangar config paths` shows where it is, by default
`~/.config/hangar/config.yaml`. You rarely edit it by hand: `hangar ai add`,
`hangar notify add`, `hangar mcp server add` and `hangar attach` write it for
you, and so do the dashboard's settings pages. To check or inspect
it:

```sh
hangar config validate      # strict validation; errors name the offending field
hangar config view          # the effective configuration, after HANGAR_* overrides
```

The dashboard's **Configuration** page edits the file with live validation.
Every change made through hangar (CLI or dashboard) is validated first and
backs up the previous version to `<state>/backups/config` (the last 20 are
kept; restore them from that page). Saving from the editor keeps your
comments and formatting exactly; commands and settings forms rewrite the
file without comments, so keep notes elsewhere or rely on the backups.
A running dashboard or background service picks up edits made in another
editor within a second; settings marked as needing a restart, such as
`ui.address`, apply when the server restarts.

A complete example (also in [examples/config/config.yaml](examples/config/config.yaml)):

```yaml
log:
  level: warn                    # debug, info, warn or error
  format: text                   # text or json

ui:
  address: 127.0.0.1:4264        # loopback only; see the security notes
  openBrowser: true              # 'hangar ui' opens the dashboard

ai:
  default: copilot               # used when --provider is not given
  providers:
    copilot:
      type: copilot              # your GitHub Copilot sign-in, through the Copilot CLI
      model: gpt-5-mini
    claude:
      type: anthropic
      model: claude-sonnet-4-5
      apiKeyRef: keychain:ai-claude      # written by 'hangar ai login claude'
    vertex:
      type: gemini
      model: gemini-2.5-flash
      vertex:                            # Vertex AI with gcloud ADC, no API key
        project: my-gcp-project
        location: us-central1
    local:
      type: ollama
      model: qwen3:8b                    # private: nothing leaves your machine
    litellm:
      type: openai-compatible
      baseURL: http://localhost:4000/v1
      model: gpt-4.1
      apiKeyRef: env:LITELLM_API_KEY

targets:                         # attached clusters, always read-only
  prod:
    context: prod-openshift
    kubeconfig: /Users/me/.kube/config   # optional; default $KUBECONFIG or ~/.kube/config
    dataPolicy: redacted-cloud           # local-only (default), redacted-cloud or cloud

notify:
  channels:
    team:
      type: slack                        # slack, teams, googlechat, discord, webhook or desktop
      urlRef: keychain:notify-team       # written by 'hangar notify login team'
      minSeverity: critical
    oncall:
      type: webhook
      urlRef: env:ONCALL_WEBHOOK_URL
      events: [opened, escalated, resolved]
      targets: [prod]                    # only problems from these targets
    laptop:
      type: desktop
      events: [opened, approval]

mcp:
  servers:                       # external MCP servers whose tools the AI agent may use
    github:
      command: docker            # a stdio server, run directly (never through a shell)
      args: [run, -i, --rm, -e, GITHUB_PERSONAL_ACCESS_TOKEN, ghcr.io/github/github-mcp-server]
      env:
        GITHUB_PERSONAL_ACCESS_TOKEN: keychain:mcp-github-github_personal_access_token
      tools:
        deny: ["delete_*"]
    docs:
      url: https://mcp.example.com/mcp   # a Streamable HTTP server
      headers:
        Authorization: keychain:mcp-docs-authorization   # written by 'hangar mcp server login docs --header Authorization'
      targets: ["*"]                     # every lab and attached cluster (default: labs only)
      timeout: 1m

git:
  hosts:                         # GitHub hosts for labs that read GitHub, and the agent's Git tools
    github.com:
      tokenRef: keychain:git-github.com    # written by 'hangar git login'
    github.example.com:
      tokenRef: env:GHE_TOKEN              # GitHub Enterprise Server, token from the environment
```

### `log`

| Field | Default | Values |
|---|---|---|
| `level` | `warn` | `debug`, `info`, `warn`, `error`. `-v` and `-vv` raise it for one command. |
| `format` | `text` | `text` or `json` |

### `ui`

| Field | Default | Description |
|---|---|---|
| `address` | `127.0.0.1:4264` | Where the dashboard listens. Keep it on loopback: the dashboard can change your labs. |
| `openBrowser` | `true` | Whether `hangar ui` opens a browser |

### `ai`

`default` names the provider used when a command has no `--provider`. Each
entry of `providers` has:

| Field | Description |
|---|---|
| `type` | `copilot`, `anthropic`, `gemini`, `ollama` or `openai-compatible` |
| `model` | Model name; `hangar ai models NAME` lists what the endpoint offers |
| `baseURL` | API base URL, for gateways, proxies and self-hosted endpoints |
| `apiKeyRef` | `keychain:ENTRY` (written by `hangar ai login`) or `env:VARIABLE` |
| `vertex` | For `gemini`: `project` and `location` select Vertex AI with your gcloud credentials |

See [AI providers](guides/ai-providers.md) for each type.

### `targets`

Attached clusters for read-only AIOps, written by `hangar attach`:

| Field | Description |
|---|---|
| `context` | kubeconfig context |
| `kubeconfig` | kubeconfig file (default `$KUBECONFIG`, then `~/.kube/config`) |
| `dataPolicy` | `local-only` (default), `redacted-cloud` or `cloud`: which AI providers may see the cluster's data |

See [Attached clusters](guides/attached-clusters.md).

### `notify.channels`

| Field | Description |
|---|---|
| `type` | `slack`, `teams`, `googlechat`, `discord`, `webhook` or `desktop` |
| `urlRef` | Webhook URL reference: `keychain:ENTRY` (written by `hangar notify login`) or `env:VARIABLE`. Not used by `desktop`. |
| `events` | Any of `opened`, `escalated`, `resolved`, `rca` and `approval` (default: all) |
| `minSeverity` | `info`, `warning` (default) or `critical` |
| `targets` | Only notify about these labs and attached clusters, by name (`dev` or `lab/dev`, `prod`); default: all |

See [Notifications](guides/notifications.md).

### `mcp.servers`

External MCP servers whose tools hangar's AI agent may use, written by
`hangar mcp server add`. Each server sets exactly one of `command` (a stdio
server) or `url` (a Streamable HTTP server):

| Field | Description |
|---|---|
| `command` | Command that starts a stdio server. It runs directly, never through a shell; hangar looks it up in its own `PATH` |
| `args` | Arguments for the command |
| `env` | Environment variables added to hangar's for the command. Values are literals or secret references (`keychain:ENTRY`, `env:VARIABLE`) |
| `dir` | Working directory of the command (an absolute path) |
| `url` | Streamable HTTP endpoint (`http` or `https`) |
| `headers` | Headers sent with every request to `url`, only to that origin. Values are literals or secret references |
| `targets` | Labs and attached clusters that may use the server, by name, or `"*"` for all. Default: every lab and no attached cluster |
| `local` | Marks a stdio server that keeps data on this machine. Attached clusters with the `local-only` data policy only get local servers |
| `tools.allow` | `path.Match` patterns of the tools the agent may use (default: all) |
| `tools.deny` | Patterns of tools the agent never gets; deny wins over allow |
| `tools.readOnly` | Patterns of tools to treat as read-only, on top of those the server annotates `readOnlyHint`. Read-only tools run directly; all others need a person's approval and are offered for labs only |
| `timeout` | Bound on connecting and on each tool call, a Go duration up to `10m` (default `30s`) |
| `disabled` | Keep the server configured but never start or use it |

`hangar mcp server login NAME --env VAR` (or `--header NAME`) stores a
credential in the keychain as `mcp-NAME-KEY` and writes the reference. See
[External MCP servers](guides/mcp.md#external-mcp-servers).

### `git.hosts`

GitHub hosts, keyed by host name (`github.com`, or a GitHub Enterprise
Server such as `github.example.com`), written by `hangar git login`. Labs
whose blueprint sets `spec.git.provider: github` register their
repositories in Argo CD with the host's token, and the agent's
`gitops_changes` and `propose_pull_request` tools use it.

| Field | Description |
|---|---|
| `tokenRef` | The access token: `keychain:git-HOST` (`hangar git login`) or `env:VARIABLE` (`--env`). Without it, hangar asks the GitHub CLI (`gh auth token --hostname HOST`) |
| `apiURL` | REST API base, if not the usual one (`https://api.github.com` for github.com, `https://HOST/api/v3` otherwise) |

github.com needs no entry when you are signed in with the GitHub CLI. See
[GitHub instead of Gitea](guides/gitops.md#github-instead-of-gitea).

## Environment variables

| Variable | Effect |
|---|---|
| `HANGAR_LAB` | The lab to operate on, like `--lab` |
| `HANGAR_HOME` | Keep config, state and caches under this one directory |
| `XDG_CONFIG_HOME`, `XDG_STATE_HOME`, `XDG_CACHE_HOME` | Standard locations of the config, state and cache directories |
| `HANGAR_LOG_LEVEL`, `HANGAR_LOG_FORMAT` | Override `log.level` and `log.format` |
| `HANGAR_UI_ADDRESS` | Override `ui.address` |
| `HANGAR_AI_DEFAULT` | Override `ai.default` |
| `HANGAR_CONTAINER_ENGINE` | `docker` or `podman`, when both are installed |
| `HANGAR_EGRESS` | `auto` (default), `direct` or `proxy`: how image caches reach the internet; see [Corporate networks](guides/corporate-networks.md) |
| `NO_COLOR` | Disable colors, like `--no-color` |

## Global flags

Every command accepts:

| Flag | Effect |
|---|---|
| `--lab NAME` | Lab to operate on |
| `--config FILE` | Use another global config file |
| `-o, --output table\|json\|yaml` | Output format; JSON and YAML are stable for scripts |
| `-v`, `-vv` | Debug or trace logging |
| `-y, --yes` | Assume yes for confirmation prompts |
| `--no-color` | Disable colors |

## Exit codes

| Code | Meaning |
|---|---|
| 0 | Success |
| 1 | Error |
| 2 | Usage error, such as an unknown flag or an invalid argument |
| 3 | Precondition failed, such as a missing container engine or an unready lab (try `hangar doctor`) |
| 4 | Changes detected (`hangar plan --detailed-exitcode`, `hangar iac plan --exit-code`) |
| 130 | Interrupted |
