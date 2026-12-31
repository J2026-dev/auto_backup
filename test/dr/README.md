# Linux Agent 灾备演练夹具

只需 Linux Python 3.9+ 标准库（含 `sqlite3`）。从仓库根目录执行。用同一个普通用户、支持 Linux 权限和链接的本地文件系统；WSL 推荐 `/tmp`，不要把数据放在 `/mnt/c` 或 `/mnt/d`。脚本不调用 Agent、不连接 WebDAV、不需要凭据。

## 两次备份、两次恢复

```bash
W=/tmp/dr-demo    # 选一个尚不存在的绝对路径
python3 test/dr/dr.py init "$W"
python3 test/dr/dr.py v1 "$W"
```

**只备份 `$W/source/`**。等待 Agent 完成 v1 并记下快照 ID；若后端只保留当前版本，先恢复并验证 v1，或使用独立备份目标。然后再执行：

```bash
python3 test/dr/dr.py v2 "$W"
```

对同一路径做第二次备份。用 Agent 将两版分别恢复到不同的全新目录。下面的路径指**直接包含 `site/`、`db/`、`uploads/` 的实际恢复根**；若保留了原绝对路径层级，请补全路径。不要将两个版本覆盖恢复到一起。

```bash
python3 test/dr/dr.py verify "$W" v1 /tmp/restored-v1 --http
python3 test/dr/dr.py verify "$W" v2 /tmp/restored-v2 --http
```

- 每版约 6 MiB。大文件保持不变；v2 增删和改名上传文件、更新首页、配置权限、日志及订单。SQLite 用在线 backup API 生成独立快照。`$W/retired-v1/` 仅保存移出的旧文件，不是完整备份。
- 独立保管 `$W/manifests/v1.json`、`v2.json`。`verify` 不依赖源树。若原工作区丢失，先 `init` 新工作区，再把可信的清单文件放进它的 `manifests/`（归运行用户所有，权限 0600），无需重新生成数据或复制旧标记。
- 校验包含根目录、空目录、缺失/额外项、类型、大小、SHA-256、权限、UID/GID、mtime、符号链接目标及硬链接分组。SQLite 以只读方式检查 `integrity_check`、逐笔订单及实付合计（v1：2590 分，v2：11390 分）。元数据丢失也判为失败，不自动修复。成功退出 0，差异或错误非 0。
- 可选 `--http` 通过文件校验后，短暂监听 `127.0.0.1` 随机端口，自测首页、CSS、中文下载及读取恢复配置和数据库的 `/api/summary`，随后关闭。不执行恢复的脚本，不对外提供目录浏览。

## 隔离与自测

工作目录的父目录必须已存在，共享可写时须有 sticky bit（如 `/tmp`）。路径不能含 `..` 或经过符号链接。脚本检查工作标记、目录身份并加锁；当前版本重跑只校验，v2 前先严格检查 v1。不要并发修改源树或恢复树。中断、回退或重新演练请换新目录，无清空命令。

```bash
python3 -I -B test/dr/test_dr.py
```

自测只在 `/tmp` 下新建私有临时目录，模拟保留元数据的本地恢复并注入错误，结束时仅清理自测临时目录。它不代替实际 Agent / WebDAV 端到端演练。
