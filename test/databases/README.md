# Linux Agent 数据库灾备夹具

`fixture.py` 是单文件 Python 3 标准库程序，目标为 Ubuntu 24.04。只做本机数据生成、导出和恢复校验，不调用 apt、restic、SSH、systemd 或系统数据库管理工具。备份和恢复路径由 Agent 负责。

## 部署约定

- 用专用、没有生产权限的非 root Linux 账户运行。脚本拒绝 root，不自行创建账户、切换身份或改既有权限。
- 默认 `--prefix /opt/auto-backup-dr/deps`（环境变量 `AUTO_BACKUP_DR_PREFIX`）。将同架构 Ubuntu 24.04 的 `postgresql-16`、`postgresql-client-16`、`mariadb-server-core`、`mariadb-client-core`、`redis-tools`、`redis-server` 以及缺少的依赖 `.deb` 叠加解包到该目录，保留原有路径和软链接。只解包，不安装或运行维护脚本。若下载机已装某个包，`--download-only` 可能跳过它；请按下面的文件清单核对，不要借用系统数据库程序。
- 默认 `--root /var/lib/auto-backup-dr`（环境变量 `AUTO_BACKUP_DR_ROOT`）。请事先准备真实、无符号链接的根目录，由专用账户或 root 所有，组和其他人不可写。根目录如不可由专用账户写入，请预建 `databases/`、`dumps/`，两者必须归该账户所有、权限 `0700`。自定义根目录应简短、不含逗号，以满足 Unix socket 路径长度限制。依赖目录必须可信且可读、可执行。

| 引擎 | 前缀下的关键路径 |
| --- | --- |
| PostgreSQL 16 | `usr/lib/postgresql/16/bin/{initdb,postgres,psql}`、`usr/share/postgresql/16/`、相应库 |
| MariaDB 10.11 | `usr/sbin/mariadbd`、`usr/bin/mariadb`、`usr/share/mysql/`（包括语言文件）、`usr/lib/mysql/plugin/` 中所需插件 |
| Redis 7 | `usr/bin/redis-server` 及其链接目标、`usr/bin/redis-cli` |

脚本使用前缀内的绝对程序路径，构建独立的 `PATH`、多架构 `LD_LIBRARY_PATH`、`HOME`、`TMPDIR`，指定 PostgreSQL 的 share 和 MariaDB 的 basedir、share、plugin 位置。仅需系统 Python 3、常规系统运行库及上述包，无需 pip、`mariadb-install-db`、`mariadb-dump` 或完整的 `mariadb-server` 服务包。

## Agent 调用

以下为在指定测试机上以专用账户调用的示例，不需要先启动任何服务：

```sh
python3 test/databases/fixture.py seed v1 --tag run1
python3 test/databases/fixture.py seed v2 --tag run2
```

只在相应命令退出码为 0 后备份 **`/var/lib/auto-backup-dr/dumps/run1/`** 或 **`/var/lib/auto-backup-dr/dumps/run2/`**，不要备份原始实例目录。每个目录都是一份独立快照，包含 `postgresql.sql`、`mariadb.sql`、`redis.rdb` 和最后写入的 `manifest.json`。不需要另一版数据、原实例、固定主机名或原路径。

将 restic 恢复出的、**直接含有 `manifest.json` 的目录**传给 `--dumps`，可以是只读目录：

```sh
python3 test/databases/fixture.py verify --dumps /restore/run1 --expect v1 --tag check1
python3 test/databases/fixture.py verify --dumps /restore/run2 --expect v2 --tag check2
```

- `--expect` 可省略，此时从清单读取版本。建议指定，以便发现拿错但本身完整的快照。
- `--prefix`、`--root`、`--tag` 可放在子命令前或后。`--tag` 省略时自动生成，显式标签须匹配 `[A-Za-z0-9][A-Za-z0-9_-]{0,47}`。每次调用都要新标签，失败重试也不复用。可用另一个 `--root` 完全隔离恢复工作区。
- 成功只输出一行，例如 `OK verify v1 tag=check1 postgresql=ok mariadb=ok redis=ok`；`seed` 另带 `dumps=...`。失败返回非零，详情见 `<root>/databases/<tag>/{postgresql,mariadb,redis}.log`。失败留下的目录不是可用快照。

## 一致性与隔离边界

- 每次 `seed` 都从空目录建库，`v2` 在同一次运行中先提交 `v1`，再提交第二笔购买和地址变更，不改旧版。v1 为杭州、余额 8750 分、一笔订单；v2 为 Zürich 苏黎世、余额 6450 分、两笔订单。两种 SQL 引擎都检查外键关联的客户和订单、Unicode、金额、顺序，以及刻意回滚的写入没有生效。
- SQL 是**固定测试表的逻辑导出**，不是通用整库备份。PostgreSQL 在只读可重复读事务中、MariaDB 在 InnoDB 一致性快照中各读取两张表，按主键顺序生成建表和插入语句。Redis 使用 `MULTI/EXEC`、`DISCARD` 和同步 `SAVE`，检查字符串、哈希、列表、键数和无过期时间。三个引擎顺序运行，没有并发业务写入，不提供跨引擎分布式快照。
- `verify` 先核对版本、文件大小、SHA-256 和限定的 SQL 内容，再把实际 SQL 导入新建实例、把 RDB 复制到新目录后启动 Redis，重新查询并核对业务值。每个载荷限制 1 MiB。清单用于检出损坏，不是签名；只使用可信备份中的本夹具快照，不要提供来源不明的 RDB。
- PostgreSQL 使用 `-h ''` 和私有 socket；MariaDB 使用 `--no-defaults --skip-networking --skip-grant-tables`，只为夹具创建空的 `mysql/` 和业务库，不依赖系统授权表；Redis 使用 `--port 0`。依靠专用账户和 `0700` 目录隔离，不能作为生产配置。客户端也显式指定私有 socket，不继承数据库连接或口令环境变量。
- 每个服务前台运行并由脚本等待退出。正常、异常、收到 INT/TERM/HUP 时都执行停止流程；仅向本次子进程组发信号，超时强制结束并报错。Linux 父进程死亡信号作为直接子进程的兜底。Agent 取消时请先发 TERM 并留出停止时间，不要按进程名批量终止数据库。
- `seed` 保留已停止的数据目录和快照；`verify` 只留当前标签日志。自动清理限于本次随机创建的私有 socket 和临时恢复目录，不清空标签、旧数据或传入的快照，不提供批量删除命令。异常断电或强杀后如有残留，请使用新标签。
