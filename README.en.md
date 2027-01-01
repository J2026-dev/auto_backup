# auto_backup

<!-- markdownlint-disable MD013 -->

> Deploy Agents like probes, manage backups like a centralized backup platform.

**Language:** [中文](README.md) | English

[Latest release](https://github.com/J2026-dev/auto_backup/releases/latest) · Agent: [Linux AMD64](https://github.com/J2026-dev/auto_backup/releases/latest/download/auto_backup-agent-linux-amd64) · [Linux ARM64](https://github.com/J2026-dev/auto_backup/releases/latest/download/auto_backup-agent-linux-arm64) · [SHA-256](https://github.com/J2026-dev/auto_backup/releases/latest/download/checksums.txt)

[J2026-dev/auto_backup](https://github.com/J2026-dev/auto_backup) is based on [momo-z/VaultFleet](https://github.com/momo-z/VaultFleet). Thank you to the original author and contributors. This fork retains the original [MIT license and copyright notice](LICENSE).

auto_backup is a centralized backup management system for multiple VPS or Linux servers. It uses a **Master + Agent** architecture: the Master provides the Web UI, API, policy management, task history, snapshots, and notifications; each Agent connects back to the Master, receives backup policies, and writes backup data directly to object storage, WebDAV, SFTP, cloud drives, or other rclone backends through `restic` and `rclone`.

Backup data does not pass through the Master. The Master manages the control plane and metadata; Agents execute jobs and upload data.

**Using WebDAV?** Start with the [WebDAV guide](docs/webdav.md). Check write access, run an Agent backup, then restore it to an empty directory. A successful connection alone does not establish recoverability. See the [recovery checklist](docs/disaster-recovery.md) and [two-host validation report](docs/validation.md) (in Chinese).

![Dashboard with sample data](docs/screenshots/dashboard.png)

## Features

- **Outbound-only Agents**: nodes do not need inbound ports.
- **Centralized backup policies** for paths, excludes, cron schedules, retention, task timeout, and storage settings.
- **Web console** for dashboard, nodes, storage, policies, tasks, snapshots, notifications, and system management.
- **One-time enrollment tokens** exchanged for long-lived Agent tokens after enrollment.
- **Encrypted restic repositories** with configurable per-Agent passwords; Master-side secrets are encrypted with `/data/master.key`.
- **Direct storage writes** through rclone to S3 / R2 / MinIO, WebDAV, SFTP, local paths, or other backends.
- **Backup progress and cancellation** for long-running jobs, with policy-level timeout settings.
- **Snapshot browsing and selective restore** for whole snapshots or selected paths.
- **Diagnostics and notifications** through Telegram, Webhook, health checks, diagnostic bundles, and Agent log collection.
- **Agent version reporting and self-update** through GitHub Release assets.

## Requirements

| Component | Requirement |
| --- | --- |
| Master | Docker / Docker Compose, or a Linux environment capable of building Go binaries |
| Agent | Linux `amd64` or `arm64`; installer requires root, Bash, curl and coreutils |
| Agent service manager | systemd, OpenRC, or installer `nohup` fallback |
| Source development | Linux, Make, Go (see `go.mod`), Node.js 24 and npm; a native Master also needs rclone |
| Storage backend | An rclone backend with list, read, write, directory creation and delete permissions, such as S3, R2, MinIO, WebDAV, SFTP, and local paths |

## Quick Start

### Names and compatibility

| Component | Name or path |
| --- | --- |
| Website, Docker container and Compose service | `auto_backup`; image: `ghcr.io/j2026-dev/auto_backup` |
| `make build-all` outputs | `bin/auto_backup-master` and `bin/auto_backup-agent` |
| Linux Agent on GitHub Releases | `auto_backup-agent-linux-amd64` or `auto_backup-agent-linux-arm64` |
| Master-hosted download | `downloads/agent-linux-<arch>` served at `/download/agent-linux-<arch>`, not the Release filename |
| New Agent installs | The installer uses `/usr/local/bin/auto_backup-agent`, the `auto_backup-agent` service and the `/etc/auto_backup/` configuration directory. |

On existing Linux nodes keep the `vaultfleet-agent` service and `/etc/vaultfleet/` configuration. Replace the binary in place without re-enrolling. Existing databases, backup metadata and repository paths remain unchanged. Update Prometheus queries from the `vaultfleet_` metric prefix to `auto_backup_`.

### 1. Start The Master

For an existing installation, [export the Master data](docs/disaster-recovery.md#主控导出) first. Stop the old container before reusing its data volume. Do not run two Masters against the same directory or re-enroll existing Agents.

From the repository root containing `docker-compose.yml`:

```bash
docker compose up -d auto_backup
```

Default image:

```text
ghcr.io/j2026-dev/auto_backup:v0.1.1
```

If your servers cannot reach GHCR or GitHub Releases, [build from source](#build-from-source).

The service listens on `http://localhost:8080` and stores persistent data in `./data`:

```text
data/
├── vaultfleet.db
├── master.key
└── rollback/
```

Alternatively, pin the image to a release with Docker. This example uses [v0.1.1](https://github.com/J2026-dev/auto_backup/releases/tag/v0.1.1):

```bash
docker run -d \
  --name auto_backup \
  -p 127.0.0.1:8080:8080 \
  -v "$(pwd)/data:/data" \
  --restart unless-stopped \
  ghcr.io/j2026-dev/auto_backup:v0.1.1
```

On first access, retrieve the bootstrap token on the Master host and enter it on the setup screen. Choose an administrator password of 12–72 UTF-8 bytes.

```bash
docker exec auto_backup cat /data/bootstrap.token
# Source installation: cat ./data/bootstrap.token
```

Do not share the token. It is not exported; the Master removes it after setup. The host port is bound to loopback by default. For remote Agents and browsers, [configure an HTTPS/WSS reverse proxy](docs/release.md#upgrade-en).

### 2. Add A Node And Install The Agent

Create a node from **Nodes** in the Web UI. The Master generates a one-time enrollment token and install command. The Web UI supports three script sources:

- GitHub raw
- GitHub with a proxy prefix
- Master-hosted `/install.sh`

Master-hosted example:

```bash
curl -fsSL --proto '=https' --proto-redir '=https' https://MASTER_HOST/install.sh | bash -s -- \
  --server https://MASTER_HOST \
  --token ek_xxxxxxxxxxxxxxxxxxxxxxxx
```

GitHub proxy example:

```bash
curl -fsSL --proto '=https' --proto-redir '=https' https://MASTER_HOST/install.sh | bash -s -- \
  --server https://MASTER_HOST \
  --token ek_xxxxxxxxxxxxxxxxxxxxxxxx \
  --github-proxy https://gh-proxy.example.com
```

The installer detects Linux architecture, installs the matching binary as `/usr/local/bin/auto_backup-agent`, reuses `restic` and `rclone` on the service PATH or downloads missing tools, creates `/etc/auto_backup/`, enrolls the Agent, and starts it with systemd, OpenRC, or `nohup`.

All three script sources default to the latest stable Agent and `checksums.txt` from this fork. The installer verifies the digest before execution. With a custom `--agent-url`, provide a trusted `--agent-sha256` as well. Use only trusted proxies. A release Master requests its own tag when Agent versions differ, including downgrades. To pin an Agent, set `auto_update: false` in `/etc/auto_backup/agent.yaml` and restart it.

### 3. Uninstall The Agent

```bash
curl -fsSL --proto '=https' --proto-redir '=https' https://raw.githubusercontent.com/J2026-dev/auto_backup/v0.1.1/build/uninstall.sh | bash
```

This stops and removes only the new `auto_backup-agent` service and executable. It preserves configuration, logs, `restic`, and `rclone`. Protect or dispose of retained credentials separately when retiring the node. **Do not uninstall to upgrade.** The installer refuses to overwrite an existing `agent.yaml`. For manual upgrades, verify the new binary for your architecture, stop the service, replace `/usr/local/bin/auto_backup-agent` in place and restart it.

### Build from source

To host your own Agent downloads, build both components on Linux. Start in the repository root if you already have a checkout.

```bash
git clone https://github.com/J2026-dev/auto_backup.git
cd auto_backup
make build-master
mkdir -p ./data/downloads
arch=amd64  # Choose amd64 or arm64 for the target Agent
GOOS=linux GOARCH="$arch" make build-agent
install -m 0644 bin/auto_backup-agent "./data/downloads/agent-linux-$arch"
sha256sum "./data/downloads/agent-linux-$arch"
./bin/auto_backup-master --data-dir ./data --addr 127.0.0.1:8080
```

For Docker, skip `make build-master` and replace the last line with `make docker-build && docker compose up -d --pull never auto_backup` to build and run the Master locally with the same `./data:/data` mount. The `downloads` directory serves public Agent binaries only. Keep configuration, keys and backups out of it.

Initialize the administrator in the Web UI and add a node. Select **Master 服务器** (Master) and expand **源码安装 / 自定义 Agent 下载**. Enter `https://MASTER_HOST/download/agent-linux-amd64` (adjust the architecture) and the SHA-256 printed above. Replace `MASTER_HOST` with a Master address reachable from the new node. Run the generated command there as root, for example:

```bash
curl -fsSL --proto '=https' --proto-redir '=https' https://MASTER_HOST/install.sh | bash -s -- \
  --server https://MASTER_HOST --token 'ek_REPLACE_ME' \
  --agent-url https://MASTER_HOST/download/agent-linux-amd64 \
  --agent-sha256 'REPLACE_WITH_THE_64_HEX_DIGITS_FROM_SHA256SUM'
```

This does not require a GHCR image or Release from this project. Build dependencies, restic and rclone may still require network access. A development Master (`dev`) does not advertise updates. Continue to [Typical Workflow](#typical-workflow).

## Typical Workflow

1. Add a backend under **Storage**. For [WebDAV (Chinese guide)](docs/webdav.md), enter the HTTPS directory URL and app password separately. Grant list, read, write, directory creation and delete permissions only in the dedicated directory. **Test connection** only lists directories from the Master. **Write verification** requires confirmation, uploads a temporary file, downloads and compares it, then attempts deletion. Neither tests an Agent backup or restore.
2. Confirm that the Agent is online under **Nodes**. Create one policy for the node with absolute source paths, a cron schedule, retention and a timeout. For WebDAV, start with the suggested transfer settings. For live databases, back up a completed, consistent database export or a cold copy taken after a clean shutdown.
3. A blank repository path on a new policy defaults to `auto_backup/<node-ID>`. Keep existing `vaultfleet/` paths unchanged. Record the resolved path and store a strong, nonempty restic password offline, separate from the storage app password.
4. Once the policy has synced, run **Back up now** for the **new repository** and check the final result in **Task history**. Retention can remove older snapshots after backup. Avoid concurrent writers to one repository.
5. Under **Snapshots**, select the node, refresh, verify the snapshot and choose **Restore**. Enter the absolute path to a **new, empty, writable directory on the Agent**. Selecting no paths restores the entire snapshot. Check file hashes, permissions and application data afterward.
6. To [restore on a replacement node (Chinese)](docs/disaster-recovery.md#换机恢复), isolate the old node and reuse the original storage root, exact repository path and restic password. Refresh snapshots after sync. Do not use the new node’s default path or start a backup to look for old data.

> **Older versions:** The installer defaults to restic `0.17.3` but may reuse existing tools. Empty passwords require `--insecure-no-password` and let anyone with repository read access restore data without a password. If `restic help | grep -F -- --insecure-no-password` returns nothing, check `PATH` and `restic version` in the Agent service environment. Do not change an existing repository’s password mode to work around a version mismatch.

## Architecture

```text
┌──────────────────────────────────────────────┐
│                   Master                      │
│  Web UI / API / SQLite / Policy / Notify      │
└──────────────────────┬───────────────────────┘
                       │ WebSocket control plane
        ┌──────────────┼──────────────┐
        ▼              ▼              ▼
   ┌─────────┐    ┌─────────┐    ┌─────────┐
   │ Agent A │    │ Agent B │    │ Agent C │
   └────┬────┘    └────┬────┘    └────┬────┘
        │              │              │
        └──────────────┼──────────────┘
                       ▼
        S3 / R2 / MinIO / WebDAV / SFTP / rclone backends
```

Design rules:

- The Master manages the control plane only. It does not receive or relay backup data.
- Agents keep a local policy copy, so scheduled backups can continue during temporary Master downtime.
- Use a separate repository path and restic password for each server.
- Agents only make outbound connections to the Master and storage backend.

## Security And Trust Boundary

- Expose the Master over HTTPS/WSS in production.
- An `ek_` enrollment token is shown only when created or regenerated and is exchanged for a long-lived Agent token. Regenerating it disconnects the old Agent; routine upgrades do not require re-enrollment.
- Admin passwords are stored as bcrypt hashes.
- Storage credentials, restic passwords, and notification secrets are encrypted in the Master database.
- Keep `/data/master.key` safe; it is required to decrypt Master-side secrets.
- The Master stores and sends the restic repository password required by Agents, so the Master host, administrator account, `vaultfleet.db`, and `master.key` are part of the trust boundary.
- Agent configuration is stored under `/etc/auto_backup/` and should be readable only by root.

Report security issues through [SECURITY.md](SECURITY.md). Do not post vulnerability details or secrets in public issues.

## Data Export And Restore

Use **System → Data management → Export data** to download the Master ZIP. It contains a consistent SQLite snapshot (`vaultfleet.db`), the matching `master.key`, policies and task history, **not the remote restic repository**. The ZIP itself is not encrypted. Encrypt it and keep a copy offsite. Do not copy just the live SQLite database file.

Use **Import data** to upload a trusted ZIP (up to 100 MiB compressed and 1 GiB expanded) with both files at its root. **Confirmation replaces current Master data.** The Master stages `/data/backup.zip` and exits. The container, process manager or operator must start it again. Startup restore archives the previous data under `/data/rollback/` before replacement. Rehearse the import and a file restore in isolation using the [disaster recovery checklist (Chinese)](docs/disaster-recovery.md).

## Operational Commands

```bash
# After updating the pinned image tag in docker-compose.yml, pull and restart
docker compose pull auto_backup
docker compose up -d auto_backup

# Follow Master logs
docker compose logs --tail=200 -f auto_backup

# Restart or stop Master
docker compose restart auto_backup
docker compose stop auto_backup
```

Agent operations (new Linux installations use `auto_backup-agent`, not the Docker service name):

```bash
# systemd
systemctl status auto_backup-agent
journalctl -u auto_backup-agent --since "24 hours ago" --no-pager
systemctl restart auto_backup-agent

# OpenRC
rc-service auto_backup-agent status
rc-service auto_backup-agent restart

# fallback mode when systemd / OpenRC is unavailable
tail -n 300 /var/log/auto_backup-agent.log
```

## Development

```bash
# Go tests
make test

# Build binaries
make build-master
make build-agent
make build-all

# Build Master Docker image
make docker-build
```

Frontend:

```bash
cd web
npm ci
npm run build
npm run test
```

## Documentation

- [中文 README](README.md)
- [WebDAV setup, write verification and first restore (Chinese)](docs/webdav.md)
- [Disaster recovery, Master import and recovery drill checklist (Chinese)](docs/disaster-recovery.md)
- [Validation report (Chinese)](docs/validation.md)
- [Protocol reference](docs/protocol.md)
- [Release guide](docs/release.md)
- [Support and log collection guide](docs/support.md)
- [Contributing guide](CONTRIBUTING.md)
- [Security policy](SECURITY.md)

## Report An Issue

For bugs or troubleshooting support, read the [support and log collection guide](docs/support.md), then open a GitHub Issue:

- [Choose an Issue type](https://github.com/J2026-dev/auto_backup/issues/new/choose)
- [Bug report](https://github.com/J2026-dev/auto_backup/issues/new?template=bug_report.yml)
- [Support request](https://github.com/J2026-dev/auto_backup/issues/new?template=support_request.yml)

Redact tokens, passwords, cookies, rclone credentials, storage secrets, notification credentials, and private endpoints before posting logs.

## License

auto_backup is released under the [MIT License](LICENSE).

## References

- [Komari Monitor](https://github.com/komari-monitor/komari)
- [Nezha](https://github.com/nezhahq/nezha)
- [restic](https://restic.net/)
- [rclone](https://rclone.org/)

<!-- markdownlint-enable MD013 -->
