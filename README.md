# xui-agent

Node agent for the 3x-UI panel ([mikus-loli/xui-panel](https://github.com/mikus-loli/xui-panel)).

A node runs this single Go binary plus Xray. The agent enrolls with the master
over outbound HTTPS, then keeps pulling its rendered Xray config, applying
inbound/client changes, reading per-client traffic from Xray's gRPC stats, and
reporting traffic, online users and host metrics back. The panel never dials the
node, so a node behind NAT or a dynamic address still works.

## Install

Take the one-time enrollment command from the panel's node dialog, or run the
script directly:

```bash
bash <(curl -fsSL https://raw.githubusercontent.com/mikus-loli/xui-agent/main/install-agent.sh) \
  --server 'https://panel.example.com:2053' --token '<enrollment-token>'
```

The script downloads the release tarball for this machine's architecture,
verifies its checksum, installs the binary to `/usr/local/bin/xui-agent`, the
Xray core and geo data under `/etc/x-ui-agent/bin/`, writes
`/etc/x-ui-agent/config.json` (mode 0600) and enables the
`x-ui-agent.service` systemd unit.

`--tag` selects the release to install and `--repo` points elsewhere; both
default to this repository and `dev-latest`.

## Configuration

`config.json` is written by the install script and can be edited afterwards:

| Key | Meaning |
| --- | --- |
| `server` | Panel URL, including any base path and port. |
| `token` | Enrollment token; the panel rotates credentials after enrolling. |
| `dataDir` | Data directory, `/etc/x-ui-agent` by default. |
| `xrayPath` | Xray binary to supervise, `dataDir/bin/xray` by default. |
| `logLevel` | `debug`, `info`, `warning` or `error`. |
| `insecureSkipTls` | Skip TLS verification (self-signed setups). |
| `caCertFile` | Extra CA bundle to trust. |
| `updateRepo` / `updateTag` | Release channel, `mikus-loli/xui-agent@dev-latest` by default. |
| `autoUpdate` | `false` pins the installed build; default is enabled. |

## Releases and updates

- A push to `main` that touches the code republishes the rolling pre-release tag
  `dev-latest` with per-commit builds for `amd64`, `arm64`, `armv7`, `armv6`, `armv5`, `386`
  and `s390x`, bundling the matching Xray core and geo data.
- Tags matching `v*.*.*` publish a stable release from that commit.
- An agent installed from a given tag self-updates from that tag: `dev-latest`
  follows the dev channel, a `vX.Y.Z` install stays on its release line.
  Per-commit builds stamp the commit, so the panel shows what each node runs.

Tarballs contain `xui-agent/xui-agent`, `xui-agent/bin/xray-linux-<arch>`,
`xui-agent/bin/geoip.dat` and `xui-agent/bin/geosite.dat`.

## Package layout

- `cmd/xui-agent` — the entry point and its flags.
- `internal/agent` — enrollment, sync loop, state, config rendering, updates.
- `internal/xray` — Xray child process supervision and stats.
- `agentproto` — the wire protocol shared with the panel.

The panel imports `agentproto` as a Go module dependency
(`github.com/mikus-loli/xui-agent/agentproto`), so a protocol change here needs a
module bump there.

## Build and test

```bash
CGO_ENABLED=0 go build ./cmd/xui-agent
go test ./...
gofmt -l .
```

CI runs the formatting check, `go vet`, the tests and a build on every push and
pull request; the release workflow builds the binary matrix.

## License

GPL-3.0, see [LICENSE](LICENSE). Derived from
[3x-ui](https://github.com/MHSanaei/3x-ui); upstream copyright and attribution
are unchanged.
