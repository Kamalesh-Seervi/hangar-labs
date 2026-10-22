# Dashboard and background service

The dashboard is hangar's mission control: everything the CLI does, in a
browser. Every command has a page (the [dashboard reference](../reference/dashboard.md)
maps them one by one, and tests fail when a new command lacks one), and the
command palette finds any of them by name. The CLI stays a full backup: both
call the same services and share the same database and locks, so you can
switch between them at any time.

## Start it

```sh
hangar ui                  # serve in this terminal and open a browser (Ctrl-C stops it)
```

If the [background service](#the-background-service) is running, `hangar ui`
opens a browser on it instead of starting a second server.

| Flag | Default | Effect |
|---|---|---|
| `--addr` | `127.0.0.1:4264` (`ui.address`) | Loopback address to listen on |
| `--no-open` | | Do not open a browser |
| `--scan-interval` | `1m` | How often running labs are scanned for problems (`0` disables) |
| `--pprof` | | Serve Go profiling endpoints to signed-in sessions |

## Find your way

The sidebar groups the pages: **Overview** and **Labs**; **AIOps**
(Problems, Approvals, Ask AI, Audit log); **Platform** (Cloud Run, GCP
emulators, Infrastructure as code, Catalog); **Integrations** (AI providers,
Notifications, Clusters, Git, MCP); and **System** (Jobs, Console, Doctor,
Certificates, Server, Configuration).

The top bar holds:

- **The lab switcher.** It picks the lab that lab pages, the palette and
  the console work on, like `--lab` or `HANGAR_LAB` in a terminal. Each
  browser remembers its own choice.
- **Search** (⌘K), which opens the command palette.
- **Meters** for running jobs, critical problems and pending approvals.
  They update live, and so does the page you are on when its data changes;
  there is nothing to refresh.
- **Appearance**: dark (the default), light or system theme, and
  comfortable or compact density.

### Command palette and shortcuts

Press ⌘K (Ctrl+K on Linux) and type. The palette finds pages, labs, open
problems, running jobs, saved conversations and actions (start or stop a
lab, scan, switch the AI provider, change the theme), and every CLI
command: typing `hangar down` or `mcp server add` opens the page that does
the same.

| Keys | Action |
|---|---|
| ⌘K | Command palette |
| `/` | Focus the search box of the page |
| `g` then `o` `l` `p` `a` `k` `j` `c` `m` `s` `d` | Go to Overview, Labs, Problems, Approvals, Ask AI, Jobs, Console, MCP, AI providers or Doctor |
| ⌘S | Save in an editor |
| `?` | Show these shortcuts |

## Pages

| Page | What you can do |
|---|---|
| Overview | Problems by severity, labs, approvals, engine capacity, recent jobs, AI providers and integrations at a glance |
| Labs | Every lab with its status; **New lab** opens a wizard that estimates CPU and memory as you pick profiles, lets Argo CD read from Gitea in the lab or from GitHub, shows the `hangar.yaml` it will write, and refuses labs that do not fit the container engine |
| Lab | Tabs for overview, endpoints (with one-click credentials), modules, a dependency graph, the blueprint editor, problems, jobs and settings. **Plan**, **Apply**, **Stop**, **Start** and **Destroy** (which asks you to type the lab's name) |
| Problems | Scan, filter, read findings and evidence, **Investigate** with AI and watch its tool calls, read the postmortem, close |
| Approvals | Review the diff of a proposed fix, then **Approve** or **Deny** |
| Audit log | Every change made from the CLI, the dashboard, MCP clients and the agent |
| Ask AI | Chat with the agent about a lab or an attached cluster, with streamed answers and saved conversations |
| Cloud Run, GCP emulators, Infrastructure as code | Deploy and delete Knative services, forward the emulators to localhost, and scaffold or plan an OpenTofu or Terraform project |
| Catalog | Browse profiles and modules |
| AI providers | Add, edit, test and remove providers, store their keys in the keychain, pick a model from the provider's list and choose the default |
| Notifications | Add, test and remove channels; store webhook URLs in the keychain |
| Clusters | Attach a kubeconfig context read-only, choose what data may leave the machine, detach |
| Git | Connect github.com or GitHub Enterprise Server with a token (kept in the keychain), an environment variable or your GitHub CLI login, and check its access to repositories. See [GitHub instead of Gitea](gitops.md#github-instead-of-gitea) |
| MCP | Connect external MCP servers (GitHub, Grafana, Dynatrace, Kubernetes or your own) for the agent, write the configs that let VS Code, Claude, Cursor or the Copilot CLI use hangar, list hangar's tools and follow MCP activity. See [MCP](mcp.md) |
| Jobs | Follow running and past jobs with live logs; cancel; prune |
| Console | Run any `hangar` command; see [below](#console) |
| Doctor | Run the checks of `hangar doctor` with their fixes |
| Certificates | Trust the lab certificate authority, or remove it |
| Server | Install, start, stop or uninstall the background service; read its log |
| Configuration | Edit `config.yaml`, change common settings in a form, and restore backups |
| About | Version, license and links |

### Editing files

The blueprint (`hangar.yaml`) and `config.yaml` open in an editor with YAML
highlighting and line numbers.

- It validates as you type with hangar's own parser and marks the lines
  with errors, so a file that would not load cannot be saved.
- ⌘S saves; Tab and Shift+Tab indent. The Save button shows unsaved
  changes, and leaving the page asks first.
- Saves keep your comments, are atomic, and refuse to overwrite a file
  that changed on disk since you opened it.
- Every save backs up the previous version: up to 20 copies each, in
  `<state>/backups/config` and `<state>/backups/labs/<lab>`. View or
  restore them from the editor; a restore backs up the current file first.

hangar also notices when `config.yaml` is edited outside the dashboard and
reloads it.

### Console

The console runs `hangar` commands from the browser, for whatever has no
button yet or when typing is faster. The leading `hangar` is optional.

- Commands run as the same binary, never through a shell: pipes, redirects
  and `$VARIABLES` are not interpreted.
- Output streams live, in color. Each run is a job, so it also shows up in
  **Jobs**.
- Tab completes commands and flags, ↑ recalls history, Ctrl+C stops the
  last run and Ctrl+L clears the screen.
- **Lab** and **Working directory** set `HANGAR_LAB` and where commands
  that read `hangar.yaml` (`plan`, `up`, `init`) run.
- The **stdin** field feeds secrets to commands such as `hangar ai login`;
  it is never logged or shown.
- `hangar ui`, `hangar daemon run` and `hangar mcp` (which would block) are
  refused. Up to four commands run at once, and each keeps its last 20,000
  lines.

## Security

The dashboard can change your labs, so it is locked down even on loopback:

- It listens on a loopback address only and rejects requests whose `Host`
  is not loopback (DNS rebinding).
- Every page needs a session. Sessions come from a sign-in link with a token
  that changes on every start. Browsers are opened with single-use links
  that expire after two minutes, so the token never shows up in process
  listings or browser history.
- Cross-origin writes are refused, and a strict Content Security Policy
  allows no inline scripts, no inline styles and no `eval`.
- Secrets you type (API keys, webhook URLs, MCP tokens) go straight to the
  OS keychain; `config.yaml` only references them.
- Destroying a lab asks you to type its name, and every change is recorded
  in the audit log as `dashboard:<your user>`.
- The dashboard writes only files you ask it to: `config.yaml` and
  blueprints (with the backups above), and MCP client configs, where it
  merges hangar's entry, keeps everything else and saves the previous file
  as `<file>.bak`.

## Accessibility

Everything works from the keyboard, and a skip link jumps past the
navigation. Controls, links and dialogs carry names for screen readers (tests
check every page). Animations stop when your system asks for reduced motion,
and the layout adapts down to phone width.

## JSON API

Signed-in sessions can also read JSON: `/api/v1/labs`, `/api/v1/labs/NAME`,
`/api/v1/problems`, `/api/v1/jobs/ID`, `/api/v1/commands` (the CLI's command
tree) and `/api/v1/palette`.

## The background service

Run the dashboard, the job runner and scheduled scans at login:

```sh
hangar daemon install      # launchd on macOS, a systemd user unit on Linux
hangar daemon status       # service, server and log location
hangar daemon logs -f
hangar daemon stop         # stop until the next login
hangar daemon start
hangar daemon uninstall
```

The **Server** page does the same. The service scans running labs every
minute and sends [notifications](notifications.md). Re-run `hangar daemon
install` (or **Reinstall** on the Server page) after upgrading hangar so the
service runs the new binary. The unit file never contains environment
variables that look like secrets.

## Jobs

Long operations (`up`, `down`, `resume`, investigations, console commands)
run as jobs whose events are stored, so you can follow one from another
terminal or the dashboard:

```sh
hangar jobs list
hangar jobs logs ID -f
hangar jobs cancel ID
hangar jobs prune --older-than 168h
```
