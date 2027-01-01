# auto_backup 发布指南 / Release Guide

**语言 / Language:** 中文 | [English](#english)

## 发布前

- 仓库为 [J2026-dev/auto_backup](https://github.com/J2026-dev/auto_backup)，安装和卸载脚本的 raw 链接固定到发布标签。确认该标签、Release 资产和脚本可供目标节点访问。无法访问预构建产物时，可按 [README 的源码安装步骤](../README.md#从源码安装) 部署。
- 确认 Actions 可以运行 [Release 工作流](../.github/workflows/release.yml)，允许发布任务写入仓库 Release 和 GHCR Packages。首次推送镜像后，将 `ghcr.io/j2026-dev/auto_backup` 设为 Public，才能匿名拉取。
- 仅使用准备正式发布的版本号。源码构建默认使用 `dev`，不会下发自动更新。`make docker-build VERSION=v0.1.0` 会将版本号写入 Master 并在本地打标签，不会自动发布 Agent。

## 发布流程

1. 确认目标提交已审查并合入 `main`。普通分支推送不发版；从分支手动运行工作流只执行检查。
2. 在目标提交上创建并推送小写 `v` 开头的标签，例如 `v0.1.0`。推送标签或在该标签上手动运行工作流会触发发布。预发布标签（例如 `v0.1.0-rc.1`）不会更新正式版 Release 的 `latest` 或 GHCR 的 `:latest`。
3. 工作流检查安装脚本和内嵌副本，构建前端，运行全量前端测试和 Go race 测试；随后构建两个 Linux Agent、生成 `checksums.txt` 并上传 GitHub Release。发布成功后才构建并推送 Linux amd64 / arm64 Master 镜像。
4. 镜像标签包含 `:v0.1.0` 和 `:sha-xxxxxxx`，正式版还会推送 `:latest`。Master 和 Agent 都内嵌相同标签。避免并行发布正式版或重跑旧标签，以免回退 `latest`。

## 安装与升级

脚本默认从 `https://github.com/J2026-dev/auto_backup/releases/latest/download/` 下载本机架构的 Agent 与 `checksums.txt`。Master 提供的 `/install.sh` 只是脚本，不会自动托管二进制。预发布、内网镜像或未发布版本请提供 `--agent-url` 和独立核对的 `--agent-sha256`。`--github-proxy` 只用于可信 GitHub 代理，不会改写自定义 URL。

当 Agent 上报的非空版本与发布版 Master 不一致时，Master 发送版本和仓库。Agent 默认从 `/releases/download/<tag>/` 取对应二进制与摘要，先校验 SHA-256 和 `--help`，然后原位替换并重启。该操作也可能降级。需手动管理时，在 `/etc/auto_backup/agent.yaml` 中设置 `auto_update: false` 并重启服务。已有配置不应重复注册或卸载。

按下方[发布核对](#verification)执行验收。若 Agent 已发布而镜像失败，先检查 GHCR 权限与多架构构建日志，仅重跑失败的任务。已分发的标签不要重写；修复后发布新补丁版本。

<a id="upgrade-zh"></a>

## 升级到 v0.1.1

1. 升级前从旧 Master 导出 ZIP 并离线加密保管；记录当前镜像版本。数据库和 `master.key` 必须配对。升级会迁移 Agent 令牌，不要让旧版 Master 直接读取已迁移的数据库。若需回滚，在隔离环境用旧版本和升级前的匹配备份验证，再切换；升级后的变化需要另行保留。回滚 Master 到 v0.1.0 时，Agent 也要回到支持该 Master 的旧版。
2. 更新 Compose 文件或镜像标签后先升级 Master。现有 Agent 的注册不受影响；旧版 Agent 可暂时以旧协议重连，新版通过 `Authorization: Bearer` 连接。检查反代会转发该头和 WebSocket Upgrade，不记录该头或旧版连接的 URL 查询串。更新 Agent 后检查其策略、定时任务、快照和恢复，不要为了升级重建节点。
3. 默认只在宿主机 `127.0.0.1:8080` 发布端口，容器内仍监听 `:8080`。对外提供 HTTPS/WSS 的反向代理应保留原始 `Host`，用实际协议和客户端地址**覆盖** `X-Forwarded-Proto`、`X-Forwarded-For`。设置 `AUTO_BACKUP_TRUSTED_PROXIES` 为 Master 实际看到的代理来源 IP 或窄 CIDR（多个用逗号分隔）。原生服务上的代理可能来自 `127.0.0.1`，Docker 中可能来自容器网关；不要盲目复用同一个值。若代理也在容器中，可通过专用 Docker 网络访问 Master，不必开放公网端口。
4. 自动化客户端登录后从响应或 `/api/auth/check` 取 `csrf_token`，在带会话 Cookie 的写请求中发送 `X-CSRF-Token`；普通写请求使用 JSON，归档导入仍用 multipart。`/metrics` 需要管理员会话或 `Authorization: Bearer <token>`，后者通过 `AUTO_BACKUP_METRICS_TOKEN` 配置。不要把令牌放进 URL 或提交到仓库。
5. WebDAV/S3/SFTP 的连接探测由 Master 发起。回环、链路本地和已知元数据地址会被拒绝。对 rclone 子进程设置出站防火墙和专用存储凭据；DNS 预检查不能代替出站限制。

## English

### Before publishing

- The repository is [J2026-dev/auto_backup](https://github.com/J2026-dev/auto_backup). Release installer and uninstaller script links are pinned to a version tag. Ensure the intended nodes can access the scripts and assets. If prebuilt artifacts are unavailable, follow the [source installation guide](../README.en.md#build-from-source).
- Enable the [Release workflow](../.github/workflows/release.yml) and allow the publishing jobs to write Releases and GHCR packages. After the initial push, make `ghcr.io/j2026-dev/auto_backup` public for anonymous pulls.
- Source builds default to `dev`, which does not advertise Agent updates. `make docker-build VERSION=v0.1.0` embeds the tag and tags the local image; it does not publish Agent assets.

### Publishing

1. Review and merge the release commit into `main`. Branch pushes do not publish; manual runs on a branch only run checks.
2. Create and push a lowercase `v` tag such as `v0.1.0` on that commit, or dispatch the workflow on the tag. A prerelease such as `v0.1.0-rc.1` does not replace the latest stable Release or `:latest` image.
3. The workflow compares both installer copies, builds the frontend, runs the full frontend suite and Go race tests, then publishes both Linux Agent binaries and `checksums.txt`. The Linux amd64 / arm64 Master image is published only after the Agent Release succeeds.
4. The image receives version and short SHA tags (`:v0.1.0`, `:sha-xxxxxxx`) and, for stable releases, `:latest`. Both binaries embed the same release tag. Avoid concurrent stable releases or republishing old tags, which could move `latest` backwards.

### Installation and updates

The installer uses `https://github.com/J2026-dev/auto_backup/releases/latest/download/` for the Agent and `checksums.txt`. The Master serves `/install.sh`, not a bundled binary. For prereleases, private mirrors or unpublished builds, specify `--agent-url` and an independently verified `--agent-sha256`. A trusted `--github-proxy` prefix applies to GitHub downloads, not custom URLs. When downloading via a third-party mirror, pin a SHA-256 obtained from a separate trusted source. A checksum manifest is not a release signature; get the script from a trusted tag and review it before running it.

A release Master notifies Agents reporting a different nonempty version. By default the Agent fetches the matching binary and checksums from `/releases/download/<tag>/`, verifies SHA-256 and `--help`, replaces the binary in place and restarts. This can downgrade an Agent. For manual updates, set `auto_update: false` in `/etc/auto_backup/agent.yaml` and restart the service. Do not re-enroll or uninstall existing nodes.

If the image build fails after publishing the Agent, review GHCR permissions and multi-platform build logs and rerun only failed jobs. Never rewrite distributed tags; publish a new patch version instead.

<a id="upgrade-en"></a>

### Upgrade to v0.1.1

1. Export a pre-upgrade Master ZIP, encrypt it offline, and record the current image version. Keep the database and `master.key` together. The upgrade migrates Agent tokens; do not start an old Master against the migrated database. To roll back, validate the old version with the matching pre-upgrade backup in isolation and account for changes made after the upgrade. A rollback to Master v0.1.0 also requires compatible older Agent binaries.
2. Upgrade the Master first using the new Compose file or image tag. Existing Agents keep their enrollment. The Master temporarily accepts legacy query tokens; new Agents connect with `Authorization: Bearer`. Forward that header and WebSocket upgrades, and keep headers and legacy query strings out of logs. After updating an Agent, check policy, schedule, snapshots and a restore without re-enrolling it.
3. The default published port is `127.0.0.1:8080`; the container still listens on `:8080`. Terminate HTTPS/WSS at a reverse proxy that preserves the original `Host` and **overwrites** `X-Forwarded-Proto` and `X-Forwarded-For` with the actual scheme and client address. Set `AUTO_BACKUP_TRUSTED_PROXIES` to the immediate proxy IP or narrow CIDR as seen by the Master (comma-separated). A native service may see `127.0.0.1`; a container may see its gateway instead. A containerized proxy can use a dedicated Docker network instead of a public backend port.
4. For automated clients, obtain `csrf_token` at login or from `/api/auth/check` and send `X-CSRF-Token` with the session cookie on writes. Use JSON except for the multipart archive import. `/metrics` requires an admin session cookie or a bearer token configured via `AUTO_BACKUP_METRICS_TOKEN`. Keep tokens out of URLs and version control.
5. The Master runs WebDAV/S3/SFTP probes. Loopback, link-local and known metadata addresses are blocked. Limit rclone egress at the network layer and use scoped storage credentials; the DNS preflight is not an egress policy.

## Verification

仅在指定测试机上执行。使用明确的发布版本核对资产。 / Run only on the designated test machine. Verify assets for an explicit release tag.

```bash
set -eu
docker pull ghcr.io/j2026-dev/auto_backup:v0.1.1
docker pull ghcr.io/j2026-dev/auto_backup:latest
base=https://github.com/J2026-dev/auto_backup/releases/download/v0.1.1
work=$(mktemp -d)
cd "$work"
for asset in auto_backup-agent-linux-amd64 auto_backup-agent-linux-arm64 checksums.txt; do
  curl -fLsS "$base/$asset" -o "$asset"
done
sha256sum -c checksums.txt
docker run --rm -p 127.0.0.1:8080:8080 ghcr.io/j2026-dev/auto_backup:v0.1.1
```

确认 `http://localhost:8080` 可加载 UI 和 `/install.sh`。在隔离节点验证注册、更新和重连，检查配置及原数据路径保持不变。 / Check the UI and `/install.sh` at `http://localhost:8080`. On an isolated node, confirm enrollment, updates, reconnection and preservation of configuration and data paths.
