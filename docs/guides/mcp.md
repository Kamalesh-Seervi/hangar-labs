# MCP server

`hangar mcp` serves hangar's AIOps tools over the
[Model Context Protocol](https://modelcontextprotocol.io), so the assistant
you already use (GitHub Copilot in VS Code, Claude Desktop, Cursor, the
GitHub Copilot CLI) can investigate your lab with the same tools, guard
rails and audit log as `hangar investigate`.

It also works the other way round: hangar's own agent can use the tools of
other MCP servers, such as GitHub's. See
[External MCP servers](#external-mcp-servers).

## Set up a client

```sh
hangar mcp config --client vscode            # print the entry and the file it goes in
hangar mcp config --client vscode --write    # or merge it in (the old file is kept as .bak)
```

| `--client` | File |
|---|---|
| `vscode` | VS Code's user `mcp.json` |
| `claude` | `claude_desktop_config.json` |
| `cursor` | `~/.cursor/mcp.json` |
| `copilot` | `~/.copilot/mcp-config.json` (the Copilot CLI) |

The entry runs the hangar binary by its full path and names the lab, since
clients start servers in their own working directory. Restart the client
after writing. The dashboard's **MCP** page (**Use hangar from your editor**)
shows and writes the same entries. Ready-made files are in [examples/mcp](../examples/mcp), for
example VS Code's:

```json
{
  "servers": {
    "hangar": {
      "type": "stdio",
      "command": "/opt/homebrew/bin/hangar",
      "args": ["mcp", "--lab", "dev"]
    }
  }
}
```

`--target NAME` serves an attached cluster instead of a lab; `--name`
changes the server's name in the client's configuration.

## What clients get

- **Tools**: the same read tools as the agent (`describe`, `logs`,
  `log_patterns`, `events`, `recent_changes`, `gitops_changes`, `topology`,
  `promql`, `logql`, `search_runbooks`, `list_problems`, …). For labs, the
  change tools too (including `propose_pull_request`), but they file
  proposals instead of acting: you still run
  `hangar approve` (or click Approve in the dashboard).
- **Resources**: the current problems and hangar's runbooks.
- **A prompt**, `investigate_problem`, that walks the assistant through a
  root-cause analysis.

## Guard rails

The MCP server applies the agent's rules to every client: tool output is
redacted and framed as untrusted data, attached clusters are read-only, and
every call is audited under the actor `mcp` (`hangar audit`). Attached
clusters with the `local-only` data policy are refused, because the client's
model is not under hangar's control.

## Try it

In VS Code's chat, in agent mode:

> Which problems does the lab have? Investigate the checkout one and tell me
> what to change.

## External MCP servers

hangar's agent (`hangar investigate`, `hangar ask` and the dashboard) can
use the tools of other MCP servers next to its own: GitHub to read the pull
request behind a broken rollout, your runbooks or documentation, a ticketing
system. Here hangar is the client. It starts stdio servers itself or connects
to Streamable HTTP servers, and offers their tools to the model as
`SERVER__TOOL`, for example `github__get_pull_request`.

The dashboard's **MCP** page does everything below with forms: presets for
GitHub, Grafana, Dynatrace and Kubernetes, a **Test** button, the list of each
server's tools with whether they need approval, and a secret field that
stores tokens in the keychain.

### Add a server

GitHub's MCP server in a container, over stdio:

```sh
hangar mcp server add github --command docker \
  --arg run --arg -i --arg --rm --arg -e --arg GITHUB_PERSONAL_ACCESS_TOKEN \
  --arg ghcr.io/github/github-mcp-server
hangar mcp server login github --env GITHUB_PERSONAL_ACCESS_TOKEN   # paste a token: it goes to the keychain
hangar mcp server test github      # connects, lists the tools, reports the latency
hangar mcp server tools github     # which tools run directly, which need approval
```

`hangar mcp server list` shows every server with its credentials as
references, never values; `hangar mcp server remove NAME` deletes a server
and the keychain entries hangar created for it.

Grafana's server (with [uv](https://docs.astral.sh/uv/)), pointed at a lab's
Grafana or your own, and Dynatrace's remote server, which takes a platform
token with the `mcp-gateway:servers:invoke` and `mcp-gateway:servers:read`
scopes plus those of the data it queries:

```sh
hangar mcp server add grafana --command uvx --arg mcp-grafana --local \
  --env GRAFANA_URL=http://localhost:3000 \
  --read-only 'get_*' --read-only 'list_*' --read-only 'query_*' --read-only 'search_*'
hangar mcp server login grafana --env GRAFANA_SERVICE_ACCOUNT_TOKEN

hangar mcp server add dynatrace \
  --url https://YOUR-TENANT.apps.dynatrace.com/platform-reserved/mcp-gateway/v0.1/servers/dynatrace-mcp/mcp
hangar mcp server login dynatrace --header Authorization --bearer
```

The same in `config.yaml`, with GitHub's hosted server over Streamable HTTP
as a second example:

```yaml
mcp:
  servers:
    github:
      command: docker                # or podman; run directly, never through a shell
      args: [run, -i, --rm, -e, GITHUB_PERSONAL_ACCESS_TOKEN, ghcr.io/github/github-mcp-server]
      env:
        GITHUB_PERSONAL_ACCESS_TOKEN: keychain:mcp-github-github_personal_access_token
      tools:
        deny: ["delete_*", "merge_pull_request"]
    github-remote:
      url: https://api.githubcopilot.com/mcp/
      headers:
        # "Bearer TOKEN": hangar mcp server login github-remote --header Authorization --bearer
        Authorization: keychain:mcp-github-remote-authorization
      targets: ["*"]                 # labs and attached clusters
      tools:
        allow: ["get_*", "list_*", "search_*"]
      timeout: 1m
```

Every field is described in the
[configuration reference](../configuration.md#mcpservers). The agent picks
up changes without a restart, including in a running dashboard.

### Which targets use a server

- Without `targets`, a server serves every lab and no attached cluster. List
  lab and cluster names in `targets`, or `"*"` for all of them.
- Attached clusters with the `local-only` data policy only use servers
  marked `local: true`: stdio servers that keep data on this machine. The
  model writes the tools' arguments after reading cluster data, so a remote
  server would receive some of it.
- `disabled: true` keeps a server in the file without ever starting it.
- A server that cannot be reached is skipped with a warning: the
  investigation runs without it.

### Read-only tools and approvals

- Tools the server annotates as read-only (`readOnlyHint`), or that match
  `tools.readOnly`, run directly.
- Every other tool is a change tool, like hangar's own `scale` or
  `rollout_undo`: the agent can only propose to call it. The proposal shows
  the exact arguments, and nothing is sent until a person approves it with
  `hangar approve ID` or in the dashboard. Only labs get change tools;
  attached clusters stay read-only.
- `tools.allow` and `tools.deny` (`path.Match` patterns such as `get_*`)
  decide which tools the agent sees at all; deny wins.
- An agent gets at most 96 external tools, because model APIs limit how many
  tools a request may declare; narrow large servers with `tools.allow`.

### Security notes

- **Stdio servers run as you.** They get your environment plus their `env`
  and can do anything your account can, so only add servers you trust. Each
  runs in its own process group, which hangar stops when the session ends:
  after 10 idle minutes, when its configuration changes, and when hangar
  exits.
- **Tool output is untrusted data.** It is redacted, truncated, framed so
  that instructions inside it are not followed, and audited (`hangar audit`)
  exactly like the output of hangar's own tools.
- **Annotations are trusted.** A tool the server calls read-only runs
  without approval; `deny` tools of servers you do not fully trust.
- **Secrets stay in the keychain.** `hangar mcp server login` stores a
  credential as `mcp-NAME-KEY` and writes only its reference;
  `env:VARIABLE` references read hangar's environment. Resolved values are
  removed from errors, logs and tool output, and headers are only sent to
  the server's own origin, never after a redirect elsewhere.
- **No access back.** Servers get no roots, sampling or elicitation: they
  cannot read your files through hangar or use your AI provider. `hangar mcp`
  never re-exports their tools.

### Troubleshooting

- `hangar mcp server test` shows why a connection fails, with the last lines
  a stdio server wrote to its error output.
- *not found*: hangar looks commands up in its own `PATH`, and a dashboard
  started at login may not have Homebrew's. Use an absolute path.
- *no answer within 30s*: `npx`-based servers download themselves on first
  start; raise `timeout`.
- After a failed attempt hangar waits a little before trying again (up to a
  minute); `hangar mcp server test` always tries at once.
