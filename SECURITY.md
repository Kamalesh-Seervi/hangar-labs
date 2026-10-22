# Security policy

## Supported versions

hangar is pre-1.0: only the latest release receives security fixes.

## Reporting a vulnerability

Please report vulnerabilities **privately** through GitHub's
[private vulnerability reporting](https://github.com/Kamalesh-Seervi/hangar-labs/security/advisories/new).
Don't open a public issue.

Include the hangar version (`hangar version`), your OS, the impact, and
steps to reproduce. You'll get an acknowledgement within a week; we
coordinate a fix and a disclosure date with you, and credit you in the
advisory unless you prefer otherwise.

## Security model

hangar is a single-user development tool. What it is designed to guarantee:

| Area | Guarantee |
|---|---|
| Local CA | Certificates are name-constrained to development domains (`localhost`, `test`, `internal`, `home.arpa`, `sslip.io`, `nip.io`) and loopback addresses. Trusting the CA with `hangar trust` cannot enable impersonation of real websites. The CA key is stored with mode 0600. |
| Dashboard | It listens on loopback only and refuses non-loopback `Host` headers (DNS rebinding). Every page needs a session obtained from a sign-in link; the token changes on every start, and browser links are single-use and expire after 2 minutes. Cross-origin writes are blocked, and the strict Content Security Policy allows no inline scripts or styles and no `eval`. Its console runs `hangar` itself as your user, never through a shell, and refuses commands that would block. Secrets typed into it (API keys, webhook URLs, MCP tokens) go straight to the OS keychain and are never echoed back or logged. It writes only `config.yaml` and lab blueprints (after validating them, keeping a backup of the previous version and refusing to overwrite a file that changed since it was opened) and the MCP client configs you ask for (merging hangar's entry and saving the previous file as `.bak`). Every change is audited as `dashboard:<user>`. |
| Lab gateway | Lab web UIs and APIs are published on `127.0.0.1` only. Those that `hangar up` lists without a login (the Tekton and Argo Rollouts dashboards, which can change workloads, Prometheus, Alertmanager, podinfo and the GCP emulator APIs) are open to anything that runs on this machine; the others need the credentials from `hangar creds`. |
| Secrets | Lab passwords are derived from a per-lab seed (0600) and never stored in the database or logs. The security profile's OpenBao unseals itself with a key derived the same way and kept in a Secret in the lab, which is right for a lab and wrong for production. Log attributes with sensitive names are redacted. The background service's unit file never contains variables that look like secrets. |
| Attached clusters | Real clusters are attached read-only, enforced in the HTTP transport. Writes, `exec`/`attach`, port-forward and `nodes/proxy` are refused before any request leaves the process, and the AI agent and MCP clients get no change tools for them. |
| AI agent and MCP | Secret values are never read (Secrets are fetched as metadata only) and environment variable values are hidden. All tool output is redacted (private keys, JWTs, cloud and Git tokens, URL credentials, sensitive assignments, high-entropy strings) and framed as untrusted data so instructions inside cluster data are not followed. Lab changes are proposals with a diff and rollback plan that a person approves; proposals expire after 24 hours. Every tool call and decision is audited (`hangar audit`). |
| External MCP servers | Servers you add with `hangar mcp server add` run as your user: stdio servers start directly (never through a shell) with your environment plus their `env`, in their own process group, which is stopped when the session ends, idles for 10 minutes or hangar exits. Their tool output is redacted, truncated, framed as untrusted data and audited like hangar's own tools. Only tools the server annotates read-only (or that `tools.readOnly` lists) run directly; all others file proposals that a person approves, and only labs get them. A server serves labs only unless its `targets` list a cluster, and `local-only` clusters only use servers marked `local`. Credentials live in the OS keychain or come from `env:` references; their values are removed from errors, logs and tool output, and headers are only sent to the server's own origin. Servers get no roots, sampling or elicitation, and `hangar mcp` does not re-export their tools. hangar trusts a server's read-only annotations, so add only servers you trust. |
| Data policies | Each attached cluster has a data policy: `local-only` (default; only local models such as Ollama), `redacted-cloud` (emails and IPs pseudonymized on top of redaction) or `cloud`. `hangar mcp` refuses to serve `local-only` targets. |
| AI credentials | API keys are stored in the OS keychain or referenced from environment variables, never in config files or the database. The Copilot provider uses your Copilot CLI sign-in and runs it with hangar's tools only, in an empty working directory. Gemini on Vertex AI uses Google Application Default Credentials; hangar requests short-lived access tokens and never stores them. |
| Notification webhooks | Webhook URLs are credentials: `hangar notify login` stores them in the OS keychain, the config file only references them, they must use HTTPS (plain HTTP only on loopback), and they are removed from every error and log line. |
| GitHub tokens | `hangar git login` stores a host's token in the OS keychain (or references an environment variable); without one, hangar asks the GitHub CLI (`gh auth token`) for it, reading its standard output, never its command line. The token leaves the machine in two places only: requests to that GitHub host, and the Argo CD repository Secrets `hangar up` creates in the lab's own cluster. It is never written into blueprints, the config file, logs or attached clusters. Commit diffs the agent reads are redacted like all tool output, and pull requests are opened only for labs, after a person approves the change, and still need review and a merge. |
| Supply chain | Releases are built by GoReleaser in GitHub Actions with pinned actions. Checksums are signed keyless with cosign, and SBOMs are published. Charts and remote manifests are pinned by version or SHA-256. |

Out of scope: other local users with access to your account, a compromised
container engine, and the security of the third-party software in the
catalog (report those upstream).
