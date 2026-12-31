# auto_backup 发布指南 / Release Guide

**语言 / Language:** 中文 | [English](#english)

## 发布前

- 仓库为 [J2026-dev/auto_backup](https://github.com/J2026-dev/auto_backup)，安装和卸载脚本的 raw 链接使用 `main`。确认分支、Release 资产和脚本可供目标节点访问。首次发布前按 [README 的源码安装步骤](../README.md#首次发布前从源码安装) 部署，不依赖本仓库的 `latest` 产物。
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

## English

### Before publishing

- The repository is [J2026-dev/auto_backup](https://github.com/J2026-dev/auto_backup). Raw installer and uninstaller links use `main`. Ensure the intended nodes can access the scripts and assets. Before the first stable release, follow the [source installation guide](../README.en.md#before-the-first-release-build-from-source).
- Enable the [Release workflow](../.github/workflows/release.yml) and allow the publishing jobs to write Releases and GHCR packages. After the initial push, make `ghcr.io/j2026-dev/auto_backup` public for anonymous pulls.
- Source builds default to `dev`, which does not advertise Agent updates. `make docker-build VERSION=v0.1.0` embeds the tag and tags the local image; it does not publish Agent assets.

### Publishing

1. Review and merge the release commit into `main`. Branch pushes do not publish; manual runs on a branch only run checks.
2. Create and push a lowercase `v` tag such as `v0.1.0` on that commit, or dispatch the workflow on the tag. A prerelease such as `v0.1.0-rc.1` does not replace the latest stable Release or `:latest` image.
3. The workflow compares both installer copies, builds the frontend, runs the full frontend suite and Go race tests, then publishes both Linux Agent binaries and `checksums.txt`. The Linux amd64 / arm64 Master image is published only after the Agent Release succeeds.
4. The image receives version and short SHA tags (`:v0.1.0`, `:sha-xxxxxxx`) and, for stable releases, `:latest`. Both binaries embed the same release tag. Avoid concurrent stable releases or republishing old tags, which could move `latest` backwards.

### Installation and updates

The installer uses `https://github.com/J2026-dev/auto_backup/releases/latest/download/` for the Agent and `checksums.txt`. The Master serves `/install.sh`, not a bundled binary. For prereleases, private mirrors or unpublished builds, specify `--agent-url` and an independently verified `--agent-sha256`. A trusted `--github-proxy` prefix applies to GitHub downloads, not custom URLs.

A release Master notifies Agents reporting a different nonempty version. By default the Agent fetches the matching binary and checksums from `/releases/download/<tag>/`, verifies SHA-256 and `--help`, replaces the binary in place and restarts. This can downgrade an Agent. For manual updates, set `auto_update: false` in `/etc/auto_backup/agent.yaml` and restart the service. Do not re-enroll or uninstall existing nodes.

If the image build fails after publishing the Agent, review GHCR permissions and multi-platform build logs and rerun only failed jobs. Never rewrite distributed tags; publish a new patch version instead.

## Verification

仅在指定测试机上执行。下例假定 `v0.1.0` 是最新正式版。 / Run only on the designated test machine. This example assumes `v0.1.0` is the latest stable release.

```bash
set -eu
docker pull ghcr.io/j2026-dev/auto_backup:v0.1.0
docker pull ghcr.io/j2026-dev/auto_backup:latest
base=https://github.com/J2026-dev/auto_backup/releases/latest/download
work=$(mktemp -d)
cd "$work"
for asset in auto_backup-agent-linux-amd64 auto_backup-agent-linux-arm64 checksums.txt; do
  curl -fLsS "$base/$asset" -o "$asset"
done
sha256sum -c checksums.txt
docker run --rm -p 127.0.0.1:8080:8080 ghcr.io/j2026-dev/auto_backup:v0.1.0
```

确认 `http://localhost:8080` 可加载 UI 和 `/install.sh`。在隔离节点验证注册、更新和重连，检查配置及原数据路径保持不变。 / Check the UI and `/install.sh` at `http://localhost:8080`. On an isolated node, confirm enrollment, updates, reconnection and preservation of configuration and data paths.
