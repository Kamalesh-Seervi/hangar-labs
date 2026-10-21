# Corporate networks

hangar is built to work on a managed laptop behind a proxy and a VPN.
`hangar doctor` checks the network and tells you what it decided.

## HTTP proxies

When `HTTPS_PROXY` is set, hangar measures whether the proxy or a direct
connection reaches the internet, and how fast:

```text
✓ HTTP proxy            proxy proxy.example.com:83 is reachable, and direct internet access works,
                        bypassing the proxy: image caches go direct (faster)
                        ↳ set HANGAR_EGRESS=proxy if your network requires the proxy
```

| `HANGAR_EGRESS` | Image caches and nodes |
|---|---|
| `auto` (default) | Go direct when that works, otherwise through the proxy |
| `direct` | Always direct |
| `proxy` | Always through the proxy |

On one corporate network, going direct made image pulls fifty times faster.
In direct mode, hangar also stops containerd on the nodes from using the
proxy that Podman injects into every container.

Cluster-internal names and hangar's registries are added to `NO_PROXY` on
the nodes, so traffic inside the lab never goes to the proxy.

Your own tools are another matter: when they talk to the lab, keep them off
the proxy, for example with `NO_PROXY=localhost,127.0.0.1,.localhost` in
your shell, or `curl --noproxy '*'`.

## VPNs

Some VPN clients (GlobalProtect, for one) break colima's and lima's SSH
forwarding, so `hangar doctor` cannot reach Docker. Use Podman or Docker
Desktop instead; both work behind such VPNs.

## Credential helpers

A `credHelpers` entry in `~/.docker/config.json` for a tool you are not
signed in to (often `gcloud`) makes every image pull fail with "error getting
credentials". hangar's own pulls ignore broken helpers. For your own `podman
pull` or `podman run`, use an empty auth file:

```sh
echo '{}' > /tmp/empty-auth.json
podman pull --authfile /tmp/empty-auth.json quay.io/openbao/openbao:2.7.1
```

## Trusting the lab's certificates

`hangar trust` adds hangar's CA to the OS trust store, which browsers and
most tools use. Tools with their own trust store need the CA file,
`~/.local/state/hangar/ca/ca.crt`:

| Tool | Setting |
|---|---|
| git | `git config http."https://gitea.hangar.localhost:8443/".sslCAInfo ~/.local/state/hangar/ca/ca.crt` |
| curl | `--cacert ~/.local/state/hangar/ca/ca.crt` |
| Python (requests) | `REQUESTS_CA_BUNDLE=~/.local/state/hangar/ca/ca.crt` |
| Node.js | `NODE_EXTRA_CA_CERTS=~/.local/state/hangar/ca/ca.crt` |
| OpenBao / Vault CLI | `BAO_CACERT` / `VAULT_CACERT` |
| Firefox | Settings → Privacy & Security → Certificates → Import |

The CA can only sign names under development domains (`localhost`, `test`,
`internal`, `home.arpa`, `sslip.io`, `nip.io`) and loopback addresses, so
trusting it cannot expose you to impersonation of real websites.
