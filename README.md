# auto_backup

<!-- markdownlint-disable MD013 -->

> 像探针一样部署 Agent，像备份平台一样统一编排多台 Linux 服务器的备份、快照和恢复。

**Language:** 中文 | [English](README.en.md)

[最新正式版](https://github.com/J2026-dev/auto_backup/releases/latest) · Agent：[Linux AMD64](https://github.com/J2026-dev/auto_backup/releases/latest/download/auto_backup-agent-linux-amd64) · [Linux ARM64](https://github.com/J2026-dev/auto_backup/releases/latest/download/auto_backup-agent-linux-arm64) · [SHA-256](https://github.com/J2026-dev/auto_backup/releases/latest/download/checksums.txt)

[J2026-dev/auto_backup](https://github.com/J2026-dev/auto_backup) 基于 [momo-z/VaultFleet](https://github.com/momo-z/VaultFleet) 改编，感谢原作者和所有贡献者。本项目保留原项目的 [MIT 许可证与版权声明](LICENSE)。

auto_backup 是一个面向多台 VPS / Linux 服务器的集中式备份管理系统。它采用 **Master + Agent** 架构：Master 提供 Web UI、API、策略管理、任务历史、快照和通知；Agent 安装在每台服务器上，主动连接 Master，接收备份策略，并使用 `restic` + `rclone` 将备份数据直接写入对象存储、WebDAV、SFTP、网盘或其他 rclone 后端。

备份数据不经过 Master。Master 负责控制面和元数据，Agent 负责本机执行和上传。

**使用 WebDAV？** 从[添加存储与配置传输参数](docs/webdav.md)开始。先校验读写，再由 Agent 完成一次备份并恢复到空目录。只看到连接成功，还不能证明数据可恢复。另见[主控与业务数据恢复](docs/disaster-recovery.md)及[双机验收记录](docs/validation.md)。

![仪表盘（演示数据）](docs/screenshots/dashboard.png)

## 特性

- **出站连接的 Agent**：节点不需要开放入站端口。
- **集中备份策略**：统一管理备份目录、排除规则、Cron 调度、保留策略、任务超时和存储配置。
- **Web 控制台**：提供仪表盘、节点、存储、策略、任务、快照、通知和系统管理页面。
- **一次性注册令牌**：安装时使用 `enrollment token`，注册后换发长期 `agent_token`。
- **restic 加密仓库**：可为每台 Agent 设置独立的仓库密码；Master 侧敏感配置使用 `/data/master.key` 加密保存。
- **直接写入存储端**：Agent 通过 rclone 写入 S3 / R2 / MinIO、WebDAV、SFTP、本地路径或其他后端。
- **任务进度与取消**：运行中的备份会上报阶段、文件数、字节数和传输速度，长任务支持取消和策略级超时。
- **快照浏览与选择性恢复**：支持刷新快照、浏览快照内容、恢复整份快照或选择部分路径恢复。
- **诊断与通知**：支持 Telegram、Webhook、健康检查、系统诊断和 Agent 日志收集。
- **Agent 版本感知与自更新**：Master 可识别 Agent 版本，Agent 可通过 GitHub Release 下载新版二进制并重启。

## 环境要求

| 组件 | 要求 |
| --- | --- |
| Master | Docker / Docker Compose，或能构建 Go 二进制的 Linux 环境 |
| Agent | Linux `amd64` 或 `arm64`，安装脚本需要 root、Bash、curl 和 coreutils |
| Agent 服务管理 | systemd、OpenRC，或安装脚本的 `nohup` fallback |
| 源码开发 | Linux、Make、Go（见 `go.mod`）、Node.js 24、npm；原生运行 Master 时还需要 rclone |
| 存储端 | 允许 rclone 列目录、读写、建目录和删除的后端，例如 S3、R2、MinIO、WebDAV、SFTP、本地路径 |

## 快速开始

### 新版命名与兼容性

| 用途 | 名称或路径 |
| --- | --- |
| 网站、Docker 容器、Compose 服务 | `auto_backup`，镜像 `ghcr.io/j2026-dev/auto_backup` |
| `make build-all` 构建产物 | `bin/auto_backup-master`、`bin/auto_backup-agent` |
| GitHub Release 的 Linux Agent | `auto_backup-agent-linux-amd64` 或 `auto_backup-agent-linux-arm64` |
| Master 自托管下载 | `downloads/agent-linux-<架构>`，通过 `/download/agent-linux-<架构>` 提供，与 Release 文件名不同 |
| 新安装的 Agent | 程序为 `/usr/local/bin/auto_backup-agent`、`auto_backup-agent`，配置目录仍为 `/etc/auto_backup/` |

已有 Linux 节点请保留 `vaultfleet-agent` 服务和 `/etc/vaultfleet/` 配置，按原路径替换二进制，无需重新注册。旧数据库、备份元数据和已有仓库路径保持不变。使用 Prometheus 的部署请将查询中的 `vaultfleet_` 指标前缀改为 `auto_backup_`。

### 1. 启动 Master

已有部署请先[导出主控数据](docs/disaster-recovery.md#主控导出)，停用旧容器后再复用原数据卷。不要让两个 Master 同时访问同一目录，也不要重新注册已有节点。

在包含 `docker-compose.yml` 的仓库根目录使用 Docker Compose：

```bash
docker compose up -d auto_backup
```

默认镜像：

```text
ghcr.io/j2026-dev/auto_backup:v0.1.1
```

如果服务器无法访问 GHCR 或 GitHub Release，可以[从源码安装](#从源码安装)。

服务监听 `http://localhost:8080`，数据保存在当前目录的 `./data`：

```text
data/
├── vaultfleet.db
├── master.key
└── rollback/
```

也可以用 Docker 指定正式版启动，以下以 [v0.1.1](https://github.com/J2026-dev/auto_backup/releases/tag/v0.1.1) 为例：

```bash
docker run -d \
  --name auto_backup \
  -p 127.0.0.1:8080:8080 \
  -v "$(pwd)/data:/data" \
  --restart unless-stopped \
  ghcr.io/j2026-dev/auto_backup:v0.1.1
```

首次访问时，在 Master 主机读取初始化令牌并填入设置页面。新管理员密码须为 12–72 个 UTF-8 字节。

```bash
docker exec auto_backup cat /data/bootstrap.token
# 从源码启动：cat ./data/bootstrap.token
```

不要共享令牌。令牌不包含在导出归档中，设置完成后会删除。默认只在宿主机回环地址发布端口。若远程 Agent 或浏览器需要连接，请[配置 HTTPS/WSS 反向代理](docs/release.md#upgrade-zh)。

### 2. 添加节点并安装 Agent

在 Web UI 的 **节点管理** 中创建节点后，Master 会生成一次性注册令牌和安装命令。Web UI 支持三种脚本来源：

- GitHub raw：直接从仓库下载安装脚本。
- GitHub + 代理：通过代理下载脚本和 Release 资产。
- Master 服务器：从当前 Master 的 `/install.sh` 下载脚本。

Master-hosted 示例：

```bash
curl -fsSL --proto '=https' --proto-redir '=https' https://MASTER_HOST/install.sh | bash -s -- \
  --server https://MASTER_HOST \
  --token ek_xxxxxxxxxxxxxxxxxxxxxxxx
```

GitHub 代理示例：

```bash
curl -fsSL --proto '=https' --proto-redir '=https' https://MASTER_HOST/install.sh | bash -s -- \
  --server https://MASTER_HOST \
  --token ek_xxxxxxxxxxxxxxxxxxxxxxxx \
  --github-proxy https://gh-proxy.example.com
```

安装脚本会：

1. 检测 Linux 架构，目前支持 `amd64` 和 `arm64`。
2. 下载对应架构的 Agent，安装为 `/usr/local/bin/auto_backup-agent`。
3. 复用已有的 `restic` 和 `rclone`，只下载缺少的工具。请确保服务的 PATH 包含这两个程序。
4. 创建 `/etc/auto_backup/` 配置目录。
5. 使用一次性 token 向 Master 注册。
6. 创建并启动 systemd / OpenRC 服务；没有受支持的 init system 时使用 `nohup` 启动。

三种来源只决定脚本从哪里下载。默认安装从本仓库的最新正式 Release 获取 Agent 和 `checksums.txt`，校验通过后才执行。自定义 `--agent-url` 时建议同时传入可信的 `--agent-sha256`。只使用可信代理。正式版 Master 会通知版本不同的 Agent 下载同标签资产（包括回退）；如需固定版本，在 `/etc/auto_backup/agent.yaml` 设置 `auto_update: false` 并重启 Agent。

### 3. 卸载 Agent

```bash
curl -fsSL --proto '=https' --proto-redir '=https' https://raw.githubusercontent.com/J2026-dev/auto_backup/v0.1.1/build/uninstall.sh | bash
```

该脚本仅停止并移除新版 `auto_backup-agent` 服务及其程序，保留配置、日志、`restic` 和 `rclone`。配置仍含敏感信息，退役节点时请单独妥善处理。**升级请勿卸载**。安装脚本不会覆盖已有 `agent.yaml`；手动升级请校验同架构二进制、停止服务、原位更换 `/usr/local/bin/auto_backup-agent` 后重启。

### 从源码安装

需要自行托管 Agent 时，可以在 Linux 上同时构建 Master 和 Agent。已有源码时直接进入仓库根目录。

```bash
git clone https://github.com/J2026-dev/auto_backup.git
cd auto_backup
make build-master
mkdir -p ./data/downloads
arch=amd64  # 按目标节点选择 amd64 或 arm64
GOOS=linux GOARCH="$arch" make build-agent
install -m 0644 bin/auto_backup-agent "./data/downloads/agent-linux-$arch"
sha256sum "./data/downloads/agent-linux-$arch"
./bin/auto_backup-master --data-dir ./data --addr 127.0.0.1:8080
```

使用 Docker 时，跳过 `make build-master`，用 `make docker-build && docker compose up -d --pull never auto_backup` 代替最后一行，在本机构建并启动 Master。容器仍挂载 `./data:/data`。`downloads` 是公开下载目录，只放可公开的 Agent 二进制，不放配置、密钥或备份。

打开 Web UI 初始化管理员并添加节点。选择 **Master 服务器 → 源码安装 / 自定义 Agent 下载**，填写 `https://MASTER_HOST/download/agent-linux-amd64`（按架构修改）和上一步的 SHA-256。将 `MASTER_HOST` 换成节点可达的 Master 地址，在新节点上以 root 运行生成的命令。例如：

```bash
curl -fsSL --proto '=https' --proto-redir '=https' https://MASTER_HOST/install.sh | bash -s -- \
  --server https://MASTER_HOST --token 'ek_REPLACE_ME' \
  --agent-url https://MASTER_HOST/download/agent-linux-amd64 \
  --agent-sha256 '替换为上一步的64位十六进制摘要'
```

这条路径不依赖本仓库的 GHCR 或 Release，但构建依赖、restic 和 rclone 仍可能需要联网下载。开发版 Master（`dev`）不推送更新。已按此方式安装可跳到[典型使用流程](#典型使用流程)。

## 典型使用流程

1. 在 **存储配置** 添加后端。使用 [WebDAV](docs/webdav.md) 时填写 HTTPS 目录地址，应用密码单独填写。只给专用目录授予列目录、读写、建目录和删除权限。「测试连接」仅由 Master 列目录；「写入校验」需另行确认，会上传临时文件、下载比对并尝试删除。两者都不能替代 Agent 备份和恢复演练。
2. 在 **节点管理** 确认 Agent 在线。在 **备份策略** 为该节点建立一条策略，填写源目录绝对路径、Cron、保留策略和超时。WebDAV 可从「高级传输参数」的推荐值开始。对运行中的数据库，先用数据库工具生成一致性副本，或正常停库后再做冷备。
3. 新策略的仓库子路径留空时默认为 `auto_backup/<节点ID>`。旧仓库继续使用原 `vaultfleet/` 路径，无需迁移。记录最终路径，为新仓库设置独立的非空 restic 强密码并离线保存，不要复用存储应用密码。
4. 等策略同步后，对**新仓库**点 **立即备份**，在 **任务历史** 等待成功。备份后会按保留策略清理旧快照，不要让多个节点同时写入同一仓库。
5. 在 **快照浏览** 选择节点、刷新、核对快照并点 **恢复**。填写 **Agent 上新的可写空目录**；不选路径会恢复全部。完成后比对文件摘要、权限和业务数据。
6. [换机恢复](docs/disaster-recovery.md#换机恢复)时先隔离旧节点，沿用原存储根、完整仓库子路径和原 restic 密码。同步后先刷新快照，不要用新节点的默认路径或「立即备份」寻找旧数据。

> **旧版兼容**：安装脚本默认下载 restic `0.17.3`，也会复用已有工具。空密码模式需要 `--insecure-no-password`，能读仓库的人无需密码即可恢复。若 `restic help | grep -F -- --insecure-no-password` 无输出，请核对 Agent 服务的 `PATH` 和 `restic version`。不要为解决兼容问题改变原仓库的密码模式。

## 架构

```text
┌──────────────────────────────────────────────┐
│                   Master                      │
│  Web UI / API / SQLite / Policy / Notify      │
└──────────────────────┬───────────────────────┘
                       │ WebSocket 控制面
        ┌──────────────┼──────────────┐
        ▼              ▼              ▼
   ┌─────────┐    ┌─────────┐    ┌─────────┐
   │ Agent A │    │ Agent B │    │ Agent C │
   └────┬────┘    └────┬────┘    └────┬────┘
        │              │              │
        └──────────────┼──────────────┘
                       ▼
        S3 / R2 / MinIO / WebDAV / SFTP / rclone 后端
```

关键设计原则：

- Master 负责控制面，不接收、不中转备份数据。
- Agent 保存本地策略副本，Master 离线时仍可能按计划执行备份。
- 建议为每台服务器分配独立的仓库路径和 restic 密码。
- Agent 只主动向外连接 Master 和存储端，不要求公网入站访问。

## 安全与信任边界

- 生产环境建议通过反向代理启用 HTTPS / WSS。
- 一次性 `ek_` 注册令牌仅在创建或重新生成时展示，注册成功后换取长期 Agent 令牌。重新生成会断开旧 Agent；常规升级无需重新注册。
- Master 使用 bcrypt 保存管理员密码哈希。
- rclone 配置、restic 仓库密码和通知凭据在 Master 数据库中加密保存。
- `/data/master.key` 是 Master 加密主密钥，必须和数据库一起备份并妥善保护。
- Master 会保存并向 Agent 下发执行备份所需的 restic 仓库密码，因此 Master 主机、管理员账号、`vaultfleet.db` 和 `master.key` 都属于信任边界。
- Agent 本地配置默认位于 `/etc/auto_backup/agent.yaml`，安装目录权限应限制为 root 可读写。

安全问题请按 [Security Policy](SECURITY.md) 处理，不要在公开 issue 中粘贴漏洞细节或敏感凭据。

## 数据导出与恢复

在 **系统管理 → 数据管理 → 导出数据** 下载主控 ZIP。它包含 SQLite 一致性快照 `vaultfleet.db`、匹配的 `master.key`、策略和任务记录，**不包含远端 restic 仓库**。ZIP 本身未加密，请加密后异地保存。不要在 Master 运行时只复制数据库主文件。

通过 **导入数据** 上传可信 ZIP（不超过 100 MiB，解压后合计不超过 1 GiB），根目录须有上述数据库与密钥。**确认导入会替换当前数据**：Master 保存 `/data/backup.zip` 后退出，需由容器、进程管理器或管理员重新启动。启动恢复时先归档原数据到 `/data/rollback/`。先在隔离环境按[灾难恢复与演练清单](docs/disaster-recovery.md)试导入并实际恢复文件。

## 运维常用命令

```bash
# 更新 docker-compose.yml 中固定的版本标签后拉取镜像并重启
docker compose pull auto_backup
docker compose up -d auto_backup

# 查看 Master 日志
docker compose logs --tail=200 -f auto_backup

# 重启或停止 Master
docker compose restart auto_backup
docker compose stop auto_backup
```

Agent 常用运维（新安装的 Linux 服务名为 `auto_backup-agent`，与 Docker 服务名不同）：

```bash
# systemd
systemctl status auto_backup-agent
journalctl -u auto_backup-agent --since "24 hours ago" --no-pager
systemctl restart auto_backup-agent

# OpenRC
rc-service auto_backup-agent status
rc-service auto_backup-agent restart

# 无 systemd / OpenRC 时的 fallback 日志
tail -n 300 /var/log/auto_backup-agent.log
```

## 开发

```bash
# 运行 Go 测试
make test

# 构建二进制
make build-master
make build-agent
make build-all

# 构建 Master Docker 镜像
make docker-build
```

前端开发：

```bash
cd web
npm ci
npm run build
npm run test
```

## 文档

- [English README](README.en.md)
- [WebDAV 配置、写入校验与首次恢复](docs/webdav.md)
- [灾难恢复、主控导入与恢复演练清单](docs/disaster-recovery.md)
- [测试机验收记录](docs/validation.md)
- [通信协议](docs/protocol.md)
- [发布流程](docs/release.md)
- [问题反馈和日志收集指南](docs/support.md)
- [贡献指南](CONTRIBUTING.md)
- [安全策略](SECURITY.md)

## 反馈问题

遇到 bug 或需要排障支持时，请先阅读 [问题反馈和日志收集指南](docs/support.md)。

- [选择 Issue 类型](https://github.com/J2026-dev/auto_backup/issues/new/choose)
- [Bug report](https://github.com/J2026-dev/auto_backup/issues/new?template=bug_report.yml)
- [Support request](https://github.com/J2026-dev/auto_backup/issues/new?template=support_request.yml)

发布日志前请脱敏 token、密码、cookie、rclone 凭据、存储密钥、通知凭据和私有 endpoint。

## 许可证

auto_backup 使用 [MIT License](LICENSE)。

## 参考

- [Komari Monitor](https://github.com/komari-monitor/komari)：Agent 注册、WebSocket 通信、任务下发等探针式部署体验。
- [Nezha](https://github.com/nezhahq/nezha)：Dashboard + Agent 的监控面板项目形态。
- [restic](https://restic.net/)：加密备份引擎。
- [rclone](https://rclone.org/)：多存储后端适配。

<!-- markdownlint-enable MD013 -->
