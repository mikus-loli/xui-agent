#!/bin/bash

set -euo pipefail

red='\033[0;31m'
green='\033[0;32m'
blue='\033[0;34m'
yellow='\033[0;33m'
plain='\033[0m'

AGENT_BIN="${XUI_AGENT_BIN:=/usr/local/bin/xui-agent}"
SERVICE_FILE="${XUI_AGENT_SERVICE:=/etc/systemd/system/x-ui-agent.service}"

SERVER=""
TOKEN=""
DATA_DIR="/etc/x-ui-agent"
TAG=""
REPO="mikus-loli/xui-agent"
LOG_LEVEL="warning"
DOCKER=false
CONTAINER_NAME="x-ui-agent"
# Where the data dir appears inside the container; the host copy is mounted here.
CONTAINER_DATA_DIR="/etc/x-ui-agent"

usage() {
    cat <<EOF
Install the xui-agent node agent on a Linux node.

Usage: install-agent.sh --server <url> --token <token> [options]

Required:
  --server <url>        Panel URL including any base path,
                        e.g. https://host:2053/panelpath
  --token <token>       One-time enrollment token from the panel

Options:
  --data-dir <dir>      Agent data directory (default: /etc/x-ui-agent)
  --tag <tag>           Release tag to install (default: latest stable)
  --repo <owner/repo>   GitHub repo the release comes from
                        (default: mikus-loli/xui-agent)
  --log-level <level>   Agent log level (default: warning)
  --docker              Run the agent in a container on the host network so
                        the node's inbound ports stay reachable from outside
  --help                Show this help

Example:
  install-agent.sh --server https://panel.example.com:2053/mypanel --token abc123
EOF
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        --server)    SERVER="${2:?--server requires a value}"; shift 2 ;;
        --token)     TOKEN="${2:?--token requires a value}"; shift 2 ;;
        --data-dir)  DATA_DIR="${2:?--data-dir requires a value}"; shift 2 ;;
        --tag)       TAG="${2:?--tag requires a value}"; shift 2 ;;
        --repo)      REPO="${2:?--repo requires a value}"; shift 2 ;;
        --log-level) LOG_LEVEL="${2:?--log-level requires a value}"; shift 2 ;;
        --docker)    DOCKER=true; shift ;;
        --help | -h) usage; exit 0 ;;
        *)
            echo -e "${red}Unknown option: $1${plain}" >&2
            usage >&2
            exit 1
            ;;
    esac
done

# check root
[[ $EUID -ne 0 ]] && echo -e "${red}Fatal error: ${plain} Please run this script with root privilege \n " && exit 1

if [[ -z "$SERVER" || -z "$TOKEN" ]]; then
    echo -e "${red}Error: --server and --token are required.${plain}" >&2
    usage >&2
    exit 1
fi

arch() {
    local machine
    machine=$(uname -m)
    case "$machine" in
        x86_64 | x64 | amd64) echo 'amd64' ;;
        i*86 | x86) echo '386' ;;
        armv8 | armv8* | arm64 | aarch64) echo 'arm64' ;;
        armv7 | armv7* | arm) echo 'armv7' ;;
        armv6 | armv6*) echo 'armv6' ;;
        armv5 | armv5*) echo 'armv5' ;;
        s390x) echo 's390x' ;;
        *) echo -e "${red}Unsupported CPU architecture: ${machine}${plain}" && exit 1 ;;
    esac
}

ARCH=$(arch)
echo "Arch: ${ARCH}"

# Releases publish <asset>.sha256 next to each archive. A mismatch or a failed
# sidecar download aborts the install; only a 404 is tolerated with a warning.
verify_release_checksum() {
    local url="$1" file="$2" sums="$2.sha256" code expected actual
    rm -f "${sums}"
    code=$(curl -sL --retry 3 --retry-delay 3 --connect-timeout 15 --max-time 60 -o "${sums}" -w '%{http_code}' "${url}.sha256")
    if [[ "${code}" == "404" ]]; then
        rm -f "${sums}"
        echo -e "${yellow}No checksum published for this release, skipping verification${plain}"
        return 0
    fi
    if [[ "${code}" != "200" ]]; then
        rm -f "${sums}" "${file}"
        echo -e "${red}Failed to download the checksum for $(basename "${file}") (HTTP ${code})${plain}"
        exit 1
    fi
    expected=$(awk 'NR == 1 {print $1}' "${sums}")
    actual=$(sha256sum "${file}" | awk '{print $1}')
    rm -f "${sums}"
    if [[ ! "${expected}" =~ ^[0-9a-f]{64}$ || "${expected}" != "${actual}" ]]; then
        rm -f "${file}"
        echo -e "${red}Checksum mismatch for $(basename "${file}"): expected ${expected:-<none>}, got ${actual}${plain}"
        exit 1
    fi
    echo -e "${green}Checksum verified: ${actual}${plain}"
}

TARBALL="xui-agent-linux-${ARCH}.tar.gz"
RELEASE="${TAG:-latest}"
URL="https://github.com/${REPO}/releases/${RELEASE}/download/${TARBALL}"

# Stage the archive on the install target's filesystem, not /tmp: the bundle
# carries the full panel too, and a small tmpfs /tmp cannot hold it.
mkdir -p "${DATA_DIR}"
DATA_DIR=$(realpath "${DATA_DIR}")
work_dir=$(mktemp -d "${DATA_DIR}/.xui-agent-install.XXXXXX")
trap 'rm -rf "$work_dir"' EXIT
# Inside the container the data dir is always mounted at CONTAINER_DATA_DIR, so
# the generated config has to name container paths, not the host's.
CONFIG_DATA_DIR="${DATA_DIR}"
if [[ "${DOCKER}" == "true" ]]; then
    AGENT_BIN="${DATA_DIR}/xui-agent"
    CONFIG_DATA_DIR="${CONTAINER_DATA_DIR}"
fi

echo -e "${blue}Downloading ${TARBALL} from ${REPO} (${TAG:-latest stable})...${plain}"
http_code=$(curl -fLR --retry 5 --retry-delay 3 --connect-timeout 15 --speed-limit 1 --speed-time 300 -w '%{http_code}' -o "${work_dir}/${TARBALL}" "${URL}") || true
if [[ "${http_code}" != "200" ]]; then
    echo -e "${red}Downloading ${TARBALL} failed (HTTP ${http_code:-000}).${plain}"
    if [[ -n "${TAG}" ]]; then
        echo -e "${red}Check that tag ${TAG} exists in ${REPO} and that this node can reach GitHub.${plain}"
    else
        echo -e "${red}Check that ${REPO} has a published stable release and that this node can reach GitHub.${plain}"
    fi
    exit 1
fi
if [[ ! -s "${work_dir}/${TARBALL}" ]]; then
    echo -e "${red}Downloaded release archive is empty${plain}"
    exit 1
fi
verify_release_checksum "${URL}" "${work_dir}/${TARBALL}"

echo -e "${blue}Extracting ${TARBALL}...${plain}"
tar -xzf "${work_dir}/${TARBALL}" -C "${work_dir}"
src="${work_dir}/xui-agent"

for required in xui-agent "bin/xray-linux-${ARCH}" bin/geoip.dat bin/geosite.dat; do
    if [[ ! -f "${src}/${required}" ]]; then
        echo -e "${red}Unexpected archive layout: xui-agent/${required} is missing from ${TARBALL}${plain}"
        exit 1
    fi
done

mkdir -p "${DATA_DIR}/bin"

echo -e "${blue}Installing files...${plain}"
install -m755 "${src}/xui-agent" "${AGENT_BIN}"
install -m755 "${src}/bin/xray-linux-${ARCH}" "${DATA_DIR}/bin/xray"
install -m644 "${src}/bin/geoip.dat" "${src}/bin/geosite.dat" "${DATA_DIR}/bin/"
# The agent points XRAY_LOCATION_ASSET at the xray directory, so geo data must
# sit next to the binary; the _IR/_RU variants are optional when published.
for geo in geoip_IR.dat geosite_IR.dat geoip_RU.dat geosite_RU.dat; do
    if [[ -f "${src}/bin/${geo}" ]]; then
        install -m644 "${src}/bin/${geo}" "${DATA_DIR}/bin/"
    fi
done

cat > "${DATA_DIR}/config.json" <<EOF
{
  "server": "${SERVER}",
  "token": "${TOKEN}",
  "dataDir": "${CONFIG_DATA_DIR}",
  "xrayPath": "${CONFIG_DATA_DIR}/bin/xray",
  "logLevel": "${LOG_LEVEL}"
}
EOF
# The config holds the enrollment token; keep it owner-only.
chmod 600 "${DATA_DIR}/config.json"

if [[ "${DOCKER}" == "true" ]]; then
    if ! command -v docker >/dev/null 2>&1; then
        echo -e "${red}Docker mode needs the docker CLI on this host.${plain}" >&2
        exit 1
    fi
    if ! docker info >/dev/null 2>&1; then
        echo -e "${red}The docker daemon is not reachable.${plain}" >&2
        exit 1
    fi
    # A host-network container binds the node's inbound ports directly. A bridge
    # network would hide them: inbound ports are created later and are not known
    # here, so publishing them one by one cannot work.
    image="xui-agent-runtime:$(printf '%s' "${RELEASE}" | tr -c 'a-z0-9_.-' '-' | sed -e 's/-\+$//')"
    ctx="${work_dir}/dockerctx"
    mkdir -p "${ctx}"
    cat > "${ctx}/Dockerfile" <<'EOF'
FROM alpine:3
RUN apk add --no-cache ca-certificates tzdata
ENTRYPOINT ["/etc/x-ui-agent/xui-agent", "-config", "/etc/x-ui-agent/config.json"]
EOF
    echo -e "${blue}Building runtime image ${image}...${plain}"
    docker build -q -t "${image}" "${ctx}" >/dev/null
    if systemctl is-active --quiet x-ui-agent 2>/dev/null; then
        echo -e "${yellow}A native x-ui-agent service is running; stopping it so the container can bind the ports.${plain}"
        systemctl disable --now x-ui-agent >/dev/null 2>&1 || true
    fi
    docker rm -f "${CONTAINER_NAME}" >/dev/null 2>&1 || true
    docker run -d --name "${CONTAINER_NAME}" \
        --network host \
        --restart unless-stopped \
        --ulimit nofile=1048576:1048576 \
        -v "${DATA_DIR}:${CONTAINER_DATA_DIR}" \
        "${image}" >/dev/null

    echo ""
    echo -e "${green}3x-ui agent installed in a container (host network).${plain}"
    echo -e "  Data dir:   ${DATA_DIR} (mounted at ${CONTAINER_DATA_DIR})"
    echo -e "  Config:     ${DATA_DIR}/config.json"
    echo -e "  Container:  ${CONTAINER_NAME} (${image})"
    echo ""
    echo -e "  Check status: ${blue}docker inspect ${CONTAINER_NAME}${plain}"
    echo -e "  Follow logs:  ${blue}docker logs -f ${CONTAINER_NAME}${plain}"
    exit 0
fi

cat > "${SERVICE_FILE}" <<EOF
[Unit]
Description=3x-ui agent node
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=${AGENT_BIN} -config ${DATA_DIR}/config.json
Restart=always
RestartSec=3
LimitNOFILE=1048576

[Install]
WantedBy=multi-user.target
EOF

# A reinstall overwrites config.json and the binary, so always (re)start the
# unit; enable --now alone leaves an already-running agent on the old config.
systemctl daemon-reload && systemctl enable x-ui-agent && systemctl restart x-ui-agent

echo ""
echo -e "${green}3x-ui agent installed successfully.${plain}"
echo -e "  Data dir:   ${DATA_DIR}"
echo -e "  Config:     ${DATA_DIR}/config.json"
echo -e "  Agent:      ${AGENT_BIN}"
echo -e "  Xray core:  ${DATA_DIR}/bin/xray"
echo ""
echo -e "  Check status: ${blue}systemctl status x-ui-agent${plain}"
echo -e "  Follow logs:  ${blue}journalctl -u x-ui-agent -f${plain}"
