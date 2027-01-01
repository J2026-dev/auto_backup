#!/usr/bin/env bash
set -euo pipefail

MASTER_URL=""
ENROLL_TOKEN=""
AGENT_URL=""
AGENT_SHA256=""
GITHUB_PROXY=""
GITHUB_REPO="J2026-dev/auto_backup"
INSTALL_DIR="/usr/local/bin"
CONFIG_DIR="/etc/auto_backup"
LEGACY_CONFIG_DIR="/etc/vaultfleet"
RESTIC_VERSION="0.17.3"
RCLONE_VERSION="1.70.3"

RESTIC_SHA256_AMD64="5097faeda6aa13167aae6e36efdba636637f8741fed89bbf015678334632d4d3"
RESTIC_SHA256_ARM64="db27b803534d301cef30577468cf61cb2e242165b8cd6d8cd6efd7001be2e557"
RCLONE_SHA256_AMD64="7d69057e69385f6514a9684c7eaa424d972096b130284bb34dd967c4ed4f9dad"
RCLONE_SHA256_ARM64="1b08be34622f1f9bb9b069a85d036bba822b690790215c18a9418dbaf19505fe"

usage() {
    echo "Usage: $0 --server <master-url> --token <enroll-token> [--github-proxy <proxy-url>] [--agent-url <agent-binary-url>] [--agent-sha256 <sha256>]"
    echo "Use HTTPS (HTTP only for localhost, 127.0.0.1 or [::1] development). --agent-url requires an independently verified --agent-sha256."
    exit 1
}

require_command() {
    local name="$1"
    if ! command -v "$name" &>/dev/null; then
        echo "Required command not found: $name"
        exit 1
    fi
}

ensure_command() {
    local name="$1"
    local package="${2:-$1}"
    if command -v "$name" &>/dev/null; then
        return
    fi

    echo "==> Installing dependency ${package}..."
    if command -v apt-get &>/dev/null; then
        export DEBIAN_FRONTEND=noninteractive
        apt-get update
        apt-get install -y --no-install-recommends "$package"
    elif command -v apk &>/dev/null; then
        apk add --no-cache "$package"
    elif command -v dnf &>/dev/null; then
        dnf install -y "$package"
    elif command -v yum &>/dev/null; then
        yum install -y "$package"
    else
        echo "Required command not found: $name (install package: $package)"
        exit 1
    fi

    require_command "$name"
}

while [[ $# -gt 0 ]]; do
    case $1 in
        --server)
            [[ $# -ge 2 && -n "$2" && "$2" != --* ]] || usage
            MASTER_URL="$2"
            shift 2
            ;;
        --token)
            [[ $# -ge 2 && -n "$2" && "$2" != --* ]] || usage
            ENROLL_TOKEN="$2"
            shift 2
            ;;
        --agent-url)
            [[ $# -ge 2 && -n "$2" && "$2" != --* ]] || usage
            AGENT_URL="$2"
            shift 2
            ;;
        --github-proxy)
            [[ $# -ge 2 && -n "$2" && "$2" != --* ]] || usage
            GITHUB_PROXY="$2"
            shift 2
            ;;
        --agent-sha256)
            [[ $# -ge 2 && -n "$2" && "$2" != --* ]] || usage
            AGENT_SHA256="$2"
            shift 2
            ;;
        *) usage ;;
    esac
done

if [[ -z "$MASTER_URL" || -z "$ENROLL_TOKEN" ]]; then
    usage
fi

# Do not infer loopback from DNS or a hostname prefix. The HTTP exception
# is for an explicitly addressed local development endpoint only.
validate_url() {
    local LC_ALL=C raw="$1" kind="$2" scheme authority suffix host port
    local url_re='^(https?)://([^/?#]+)(.*)$'
    local authority_re='^(\[[0-9A-Fa-f:]+\]|[a-zA-Z0-9.-]+)(:([0-9]{1,5}))?$'
    local name_re='^[a-zA-Z0-9]([a-zA-Z0-9-]*[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]*[a-zA-Z0-9])?)*$'
    [[ "$raw" != *[[:space:][:cntrl:]]* && "$raw" != *\\* && "$raw" != *'#'* ]] || return 1
    [[ "$raw" =~ $url_re ]] || return 1
    scheme=${BASH_REMATCH[1]} authority=${BASH_REMATCH[2]} suffix=${BASH_REMATCH[3]}
    [[ "$authority" =~ $authority_re ]] || return 1
    host=${BASH_REMATCH[1]} port=${BASH_REMATCH[3]:-}
    [[ "$host" =~ $name_re || "$host" == '['*:*']' ]] || return 1
    if [[ -n "$port" ]]; then
        ((10#$port > 0 && 10#$port <= 65535)) || return 1
    fi
    if [[ "$scheme" == http ]]; then
        [[ "$host" == localhost || "$host" == 127.0.0.1 || "$host" == '[::1]' ]] || return 1
    fi
    if [[ "$kind" == proxy ]]; then
        [[ "$suffix" =~ ^(/[a-zA-Z0-9._~-]+)*$ && "$suffix/" != */./* && "$suffix/" != */../* ]] || return 1
    elif [[ "$kind" == server ]]; then
        [[ "$suffix" != *'?'* ]] || return 1
    fi
    return 0
}

validate_url "$MASTER_URL" server || { echo "Invalid --server: HTTPS required except for loopback development" >&2; exit 1; }
if [[ -n "$GITHUB_PROXY" ]]; then
    while [[ "$GITHUB_PROXY" == */ ]]; do GITHUB_PROXY="${GITHUB_PROXY%/}"; done
    validate_url "$GITHUB_PROXY" proxy || { echo "Invalid --github-proxy: expected HTTPS base URL (HTTP only for loopback development)" >&2; exit 1; }
fi
if [[ -n "$AGENT_URL" ]]; then
    if [[ -z "$AGENT_SHA256" ]]; then
        echo "--agent-url requires an independently verified --agent-sha256" >&2
        exit 1
    fi
    validate_url "$AGENT_URL" agent || { echo "Invalid --agent-url: HTTPS required except for loopback development" >&2; exit 1; }
fi
if [[ -n "$AGENT_SHA256" && ! "$AGENT_SHA256" =~ ^[0-9a-fA-F]{64}$ ]]; then
    echo "--agent-sha256 must be a 64-character hex digest" >&2
    exit 1
fi

if [[ "$(id -u)" -ne 0 ]]; then
    echo "This installer must run as root"
    exit 1
fi

for dir in "$CONFIG_DIR" "$LEGACY_CONFIG_DIR"; do
    if [[ -e "$dir/agent.yaml" || -L "$dir/agent.yaml" ]]; then
        echo "Existing $dir/agent.yaml found. Upgrade the binary in place instead of enrolling again." >&2
        exit 1
    fi
done

require_command curl
require_command install
require_command mktemp

ARCH=$(uname -m)
case "$ARCH" in
    x86_64)
        ARCH="amd64"
        RESTIC_SHA256="$RESTIC_SHA256_AMD64"
        RCLONE_SHA256="$RCLONE_SHA256_AMD64"
        ;;
    aarch64)
        ARCH="arm64"
        RESTIC_SHA256="$RESTIC_SHA256_ARM64"
        RCLONE_SHA256="$RCLONE_SHA256_ARM64"
        ;;
    *) echo "Unsupported architecture: $ARCH"; exit 1 ;;
esac

OS=$(uname -s | tr '[:upper:]' '[:lower:]')
if [[ "$OS" != "linux" ]]; then
    echo "Unsupported OS: $OS (only Linux is supported)"
    exit 1
fi

proxy_url() {
    local url="$1"
    if [[ -n "$GITHUB_PROXY" ]]; then
        local prefix="${GITHUB_PROXY%/}"
        if [[ "$url" == "$prefix"/* ]]; then
            echo "$url"
        else
            echo "${prefix}/${url}"
        fi
    else
        echo "$url"
    fi
}

download() {
    local url="$1" output="$2"
    local -a transport=(--proto '=https')
    if [[ "$url" == http://* ]]; then
        validate_url "$url" agent || return 1
        transport=(--proto '=http,https' --noproxy '*')
    fi
    # Ignore curlrc, disable URL expansion, and never redirect to plaintext,
    # even when the initial URL was a local development server.
    curl -q -fsSL --globoff "${transport[@]}" --proto-redir '=https' --max-redirs 5 -o "$output" -- "$url"
}

echo "==> Installing auto_backup Agent (${OS}/${ARCH})"

tmp_dir="$(mktemp -d)"
cleanup() {
    rm -rf "$tmp_dir"
}
trap cleanup EXIT

install_file() {
    local source="$1"
    local target="$2"
    install -m 0755 -o root -g root "$source" "$target"
}

verify_sha256() {
    local expected="$1"
    local file="$2"
    printf '%s  %s\n' "$expected" "$file" | sha256sum -c -
}

if [[ -z "$AGENT_URL" ]]; then
    AGENT_URL=$(proxy_url "https://github.com/${GITHUB_REPO}/releases/latest/download/auto_backup-agent-linux-${ARCH}")
    if [[ -z "$AGENT_SHA256" ]]; then
        # A binary mirror must never choose the expected digest.
        checksums_url="https://github.com/${GITHUB_REPO}/releases/latest/download/checksums.txt"
        if ! download "$checksums_url" "${tmp_dir}/checksums.txt"; then
            echo "Cannot fetch ${GITHUB_REPO} release checksums. Supply an independently verified --agent-sha256 or allow direct GitHub access." >&2
            exit 1
        fi
        while read -r digest asset || [[ -n "$digest" || -n "$asset" ]]; do
            if [[ "$asset" == "auto_backup-agent-linux-${ARCH}" ]]; then
                if [[ -n "$AGENT_SHA256" || ! "$digest" =~ ^[0-9a-fA-F]{64}$ ]]; then
                    echo "Invalid or duplicate Agent checksum for linux-${ARCH}" >&2
                    exit 1
                fi
                AGENT_SHA256="$digest"
            fi
        done < "${tmp_dir}/checksums.txt"
        if [[ ! "$AGENT_SHA256" =~ ^[0-9a-fA-F]{64}$ ]]; then
            echo "Missing or invalid Agent checksum for linux-${ARCH}" >&2
            exit 1
        fi
    fi
fi

echo "==> Downloading auto_backup Agent..."
agent_tmp="${tmp_dir}/auto_backup-agent"
download "$AGENT_URL" "$agent_tmp"
ensure_command sha256sum coreutils
verify_sha256 "$AGENT_SHA256" "$agent_tmp"
chmod +x "$agent_tmp"
if ! "$agent_tmp" --help >/dev/null 2>&1; then
    echo "Downloaded agent binary failed startup validation"
    exit 1
fi
install_file "$agent_tmp" "${INSTALL_DIR}/auto_backup-agent"

# Do not move or wrap tools used by other backup jobs on the host.
if ! command -v restic &>/dev/null; then
    echo "==> Downloading restic..."
    ensure_command bunzip2 bzip2
    ensure_command sha256sum coreutils
    restic_archive="${tmp_dir}/restic.bz2"
    restic_bin="${tmp_dir}/restic"
    download "$(proxy_url "https://github.com/restic/restic/releases/download/v${RESTIC_VERSION}/restic_${RESTIC_VERSION}_${OS}_${ARCH}.bz2")" "$restic_archive"
    verify_sha256 "$RESTIC_SHA256" "$restic_archive"
    bunzip2 -c "$restic_archive" > "$restic_bin"
    install_file "$restic_bin" "${INSTALL_DIR}/restic"
fi

if ! command -v rclone &>/dev/null; then
	echo "==> Downloading rclone..."
	ensure_command unzip unzip
	ensure_command sha256sum coreutils
    rclone_archive="${tmp_dir}/rclone.zip"
    rclone_extract="${tmp_dir}/rclone"
    download "https://downloads.rclone.org/v${RCLONE_VERSION}/rclone-v${RCLONE_VERSION}-${OS}-${ARCH}.zip" "$rclone_archive"
    verify_sha256 "$RCLONE_SHA256" "$rclone_archive"
    unzip -q "$rclone_archive" -d "$rclone_extract"
    install_file "${rclone_extract}/rclone-v${RCLONE_VERSION}-${OS}-${ARCH}/rclone" "${INSTALL_DIR}/rclone"
fi

echo "==> Creating config directory..."
mkdir -p "$CONFIG_DIR"
chmod 700 "$CONFIG_DIR"

echo "==> Enrolling agent with master..."
"${INSTALL_DIR}/auto_backup-agent" \
    --enroll-only \
    --server "$MASTER_URL" \
    --token "$ENROLL_TOKEN" \
    --config "${CONFIG_DIR}/agent.yaml"

if [[ -n "$GITHUB_PROXY" ]]; then
    printf "github_proxy: '%s'\n" "${GITHUB_PROXY//\'/\'\'}" >> "${CONFIG_DIR}/agent.yaml"
fi

if command -v systemctl &>/dev/null && [[ -d /run/systemd/system ]]; then
    echo "==> Creating systemd service..."
    cat > /etc/systemd/system/auto_backup-agent.service <<EOF
[Unit]
Description=auto_backup Agent
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=${INSTALL_DIR}/auto_backup-agent --config ${CONFIG_DIR}/agent.yaml
Restart=always
RestartSec=10
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
EOF

    echo "==> Starting auto_backup Agent service..."
    systemctl daemon-reload
    systemctl enable auto_backup-agent
    systemctl restart auto_backup-agent
elif command -v rc-update &>/dev/null && command -v rc-service &>/dev/null; then
    echo "==> Creating OpenRC service..."
    cat > /etc/init.d/auto_backup-agent <<EOF
#!/sbin/openrc-run
name="auto_backup Agent"
command="${INSTALL_DIR}/auto_backup-agent"
command_args="--config ${CONFIG_DIR}/agent.yaml"
command_background=true
pidfile="/run/auto_backup-agent.pid"
depend() { need net; }
EOF
    chmod 0755 /etc/init.d/auto_backup-agent
    rc-update add auto_backup-agent default
    rc-service auto_backup-agent restart
else
    echo "==> No supported init system found; starting agent with nohup..."
    umask 077
    nohup "$INSTALL_DIR/auto_backup-agent" --config "$CONFIG_DIR/agent.yaml" >/var/log/auto_backup-agent.log 2>&1 &
    echo "$!" > /run/auto_backup-agent.pid
fi

echo "==> auto_backup Agent installed and running!"
echo "    Config: ${CONFIG_DIR}/agent.yaml"
