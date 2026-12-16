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

`--tag` selects the release to install and `--repo` points elsewhere; the
default is the latest stable release in this repository.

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
| `updateRepo` / `updateTag` | Release repo and optional pinned tag; empty `updateTag` follows the latest stable release in `mikus-loli/xui-agent`. |
| `autoUpdate` | `false` pins the installed build; default is enabled. |

## Releases and updates

- Tags matching `vMAJOR.MINOR.PATCH` (exactly three numeric parts, no
  prerelease suffix) publish a stable release with builds for `amd64`, `arm64`,
  `armv7`, `armv6`, `armv5`, `386` and `s390x`, bundling the matching Xray core
  and geo data. The release workflow rejects any other tag before building,
  because the agent's version parser only accepts three numeric parts.
- Release builds stamp their version tag. An agent with `updateTag` empty
  follows newer stable releases; pinning a tag stops updates beyond that tag.
- Builds without a stamped version (local builds) never self-update.

Tarballs contain `xui-agent/xui-agent`, `xui-agent/bin/xray-linux-<arch>`,
`xui-agent/bin/geoip.dat` and `xui-agent/bin/geosite.dat`.

## Migrating from the removed dev channel

Older agents installed from `dev-latest` self-updated by comparing a `commit=`
stamp in the release body. That channel no longer exists, so those agents keep
failing to find `dev-latest` every 6 hours and cannot move to a stable release
on their own. Migrate each such node in one of two ways:

- Re-enroll the node from the panel and rerun its install command; the
  installer overwrites `/etc/x-ui-agent/config.json`, installs the latest
  stable release and restarts `x-ui-agent.service`.
- Or install any stable tarball manually, remove `"updateTag": "dev-latest"`
  from `config.json` (`updateTag` empty or missing follows the latest stable
  release), and restart `x-ui-agent.service`.

If a rolling migration is needed, publish a temporary `dev-latest` prerelease
whose release body contains `commit=<7-40 hex characters from main>` and whose
assets come from a stable release. Old agents self-update to it; delete the
release afterwards.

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

CI runs the formatting check, `go vet`, the tests and a build; the release
workflow builds and publishes the binary matrix for version tags.

## License

GPL-3.0, see [LICENSE](LICENSE). Derived from
[3x-ui](https://github.com/MHSanaei/3x-ui); upstream copyright and attribution
are unchanged.
