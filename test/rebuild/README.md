# 跨机灾备演练夹具

只对隔离测试机、合成数据和独立 WebDAV 仓库使用。不要在生产或开发电脑执行，也不要把凭据、控制面 ZIP、真实备份清单、目标副本或工具日志提交到仓库。上游流程与结果见 [v0.1.1 跨机验收](../../docs/recovery-matrix.md)。

| 夹具 | 用途 |
| --- | --- |
| `control.py` | 通过环回 HTTP API 初始化测试 Master、注册节点、设置策略、触发备份/检查/恢复，以及测试 Master 导入导出。 |
| `enroll.py` | 从 0600 私有 JSON 注册隔离 Agent，把认证材料写到新配置文件；远程地址用 HTTPS，并验证 CA。 |
| `manifest.py` | 对固定的四个合成源建立严格清单并比对恢复后目录，检查摘要、文件元数据、用户 xattr 和软硬链接。不跟随符号链接。 |
| `services.py` | 以 `seed` / `verify <directory> <v1-or-v2>` 生成并验证 SQLite WAL 对照组、Git 裸库和 HTTPS 站点。 |
| `rootfs.py` | 以 `seed` / `verify <fixture-dir>` 生成并验证合成根目录。检查最终的 `RESULT SEEDED` / `RESULT VERIFIED`，不能只依赖退出码；`OBS` 报告不作为承诺的属性。 |
| `docker_fixture.sh` | `seed` / `verify <fixture-dir>`，对专用 Docker 引擎做镜像及卷的应用级重建。需显式提供隔离的 `DOCKER_HOST`（例如单独 Unix socket）；准备与源匹配的 BusyBox 镜像和 Compose。 |
| `cold-container.sh`、`cold_verify.py` | 校验合成冷备归档哈希，在无网络容器中解包并直接运行 PostgreSQL 16 与 MariaDB 10.11。只处理此演练的 v2 归档，**不得用于任意来源的归档**。 |

## 复演顺序

1. 在两台测试机准备隔离 Master、源 Agent、空恢复目录及相同架构的运行依赖。还原端不得能访问源业务文件。使用专用 WebDAV 凭据、短且无逗号的 Linux 目录和可信 HTTPS CA。
2. 默认实验目录是 `/var/lib/abm01`。在 Master 准备权限为 0700 的 `wire/`，用 0600 的 `wire/dav.json` 保存 WebDAV 的 rclone 配置映射，用 `master/bootstrap.token` 放置本次 Master 的初始化令牌。按需使用 `control.py --state` 和 `--port` 指向各隔离实例；`init`、`node` 会生成新的私有文件，重复演练需新目录。不要把文件内容作为命令参数或打印到终端。
3. 使用 `init`、`node`、`policy`、`backup` 完成两版原始快照；冷备、元数据可加独立快照。逻辑数据库夹具和 v2 业务预期见 [数据库夹具](../databases/README.md)。记录源文件清单和负对照，然后停止原实例并移开合成源数据。只传清单与一次性注册材料，不直接传业务数据。
4. 在新数据目录导入 `control.py export` 产生的 ZIP；用 `upload` / `confirm` 后按提示重启隔离 Master。用新注册替换 Agent、相同 WebDAV 根和原仓库密码，运行 `refresh` / `restore`。不要在替换节点触发备份；其策略只用于本次定位旧仓库。复演中可以选用较远的未触发时间，并在完成后关闭临时 Agent。
5. 比较清单，再实际启动恢复后的服务，不能只看任务成功状态。冷备容器需要提前准备带 `recovery-db` 非 root 账户及 PostgreSQL 16 / MariaDB 10.11 包的可信 Ubuntu 24.04 镜像；归档根应只含正常关闭的 `postgresql/`、`mariadb/` v2 夹具目录。校验清单中要有 `database-cold.tar.gz` 的 SHA-256：

   ```sh
   DOCKER_HOST=unix:///path/to/isolated/engine.sock \
     bash test/rebuild/cold-container.sh /restore/database-cold.tar.gz /private/cold.sha256 recovery-db:lab
   ```

6. 保留必要的私有验证证据，关停本轮临时服务。无并行写入时，可从可信恢复机直接执行 `restic check --read-data` 并列快照，确认不能依赖原 Master 或原 Agent 才能读取业务数据。
