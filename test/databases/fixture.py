#!/usr/bin/env python3
"""Offline, socket-only Ubuntu 24.04 database recovery fixtures. See README.md."""

import argparse
from contextlib import nullcontext
import ctypes
import hashlib
import json
import os
from pathlib import Path
import secrets
import signal
import stat
import subprocess as sp
import sys
import sysconfig
import tempfile
import time


DEFAULT_ROOT = "/var/lib/auto-backup-dr"
DEFAULT_PREFIX = "/opt/auto-backup-dr/deps"
VERSIONS = ("v1", "v2")
FILES = ("postgresql.sql", "mariadb.sql", "redis.rdb")
LIMIT = 1024 * 1024
STOP = None


class Error(Exception):
    pass


def interrupted(signum, _frame):
    # Never throw between fork and registering a child, or during shutdown.
    global STOP
    STOP = signum


def checkpoint():
    if STOP is not None:
        raise Error(f"interrupted by signal {STOP}")


def private(parent, name, *, fresh=False):
    path = parent / name
    path.mkdir(mode=0o700, exist_ok=not fresh)
    st = path.lstat()
    if not stat.S_ISDIR(st.st_mode) or st.st_uid != os.geteuid() or st.st_mode & 0o077:
        raise Error(f"need a private, owned directory (0700): {path}")
    return path


def read_file(path, limit=LIMIT):
    # Never follow a dump-file symlink, block on a FIFO, or ingest an unbounded file.
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as f:
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            raise Error(f"not a regular file: {path}")
        data = f.read(limit + 1)
    if not 0 < len(data) <= limit:
        raise Error(f"invalid snapshot size: {path}")
    return data


def write_new(path, data):
    with path.open("xb") as f:
        f.write(data)
        f.flush()
        os.fsync(f.fileno())


def manifest(version, files):
    return {"format": "auto-backup-dr/1", "version": version,
            "sha256": {k: hashlib.sha256(v).hexdigest() for k, v in files.items()}}


def load(directory, expect):
    if not stat.S_ISDIR(directory.lstat().st_mode):
        raise Error("--dumps must be a snapshot directory, not a symlink")
    meta = json.loads(read_file(directory / "manifest.json", 4096))
    version = meta.get("version") if isinstance(meta, dict) else None
    if version not in VERSIONS or (expect and version != expect):
        raise Error("missing or unexpected fixture version")
    files = {name: read_file(directory / name) for name in FILES}
    if meta != manifest(version, files):
        raise Error("wrong snapshot format or SHA-256 mismatch")
    # A checksum is not authorization to execute arbitrary SQL or client commands.
    for engine, name in zip(("postgresql", "mariadb"), FILES[:2]):
        if files[name] != export_sql(engine, expected(version)):
            raise Error(f"unexpected {name} contents")
    if not files["redis.rdb"].startswith(b"REDIS00"):
        raise Error("invalid RDB header")
    return version, files


# The two versions represent a purchase and a subsequent purchase + address change.
# Balances are integer cents. Use a stable, locale-independent order in the export.
TABLES = ("customers", "purchases")
DDL = (
    "CREATE TABLE customers (id INTEGER PRIMARY KEY, city VARCHAR(64) NOT NULL, "
    "balance INTEGER NOT NULL CHECK (balance >= 0))",
    "CREATE TABLE purchases (id INTEGER PRIMARY KEY, item VARCHAR(64) NOT NULL, "
    "amount INTEGER NOT NULL, customer_id INTEGER NOT NULL, "
    "FOREIGN KEY (customer_id) REFERENCES customers(id))",
)
FIRST = (101, "Café 茶杯 ☕", 1250, 1)
SECOND = (102, "备份盘 💾", 2300, 1)


def expected(version):
    if version == "v1":
        return ([(1, "杭州", 8750)], [FIRST])
    return ([(1, "Zürich 苏黎世", 6450)], [FIRST, SECOND])


def schema(engine):
    suffix = " ENGINE=InnoDB DEFAULT CHARSET=utf8mb4" if engine == "mariadb" else ""
    return "".join(stmt + suffix + ";\n" for stmt in DDL)


def insert(table, row):
    def literal(v):
        return str(v) if isinstance(v, int) else "'" + v.replace("'", "''") + "'"
    return f"INSERT INTO {table} VALUES ({', '.join(map(literal, row))});\n"


def seed_sql(engine, version):
    sql = schema(engine) + "BEGIN;\n" + insert("customers", (1, "杭州", 10000))
    sql += insert("purchases", FIRST)
    sql += "UPDATE customers SET balance=balance-1250 WHERE id=1;\nCOMMIT;\n"
    if version == "v2":
        sql += "BEGIN;\n" + insert("purchases", SECOND)
        sql += "UPDATE customers SET balance=balance-2300, city='Zürich 苏黎世' WHERE id=1;\nCOMMIT;\n"
    return sql.encode()


def export_sql(engine, rows):
    body = "".join(insert(t, row) for t, records in zip(TABLES, rows) for row in records)
    return (schema(engine) + "BEGIN;\n" + body + "COMMIT;\n").encode()


def snapshot(engine, client, version):
    # Both SELECTs run in one consistent snapshot, after an intentional rollback.
    begin = ("BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;" if engine == "postgresql"
             else "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ; START TRANSACTION WITH CONSISTENT SNAPSHOT;")
    query = f"""BEGIN;
UPDATE customers SET balance=1 WHERE id=1;
INSERT INTO purchases VALUES (999,'rollback',1,1);
ROLLBACK;
{begin}
SELECT id,city,balance FROM customers ORDER BY id;
SELECT id,item,amount,customer_id FROM purchases ORDER BY id;
COMMIT;
"""
    rows = ([], [])
    for line in client(query.encode()).decode().splitlines():
        fields = line.split("\t")
        if len(fields) not in (3, 4):
            raise Error(f"{engine}: unexpected query output")
        rows[len(fields)-3].append((int(fields[0]), fields[1], *map(int, fields[2:])))
    if rows != expected(version):
        raise Error(f"{engine}: business data or rollback mismatch")
    return export_sql(engine, rows)


class Runtime:
    def __init__(self, prefix, work, sockets):
        self.work, self.sockets = work, sockets
        self.prefix = prefix.resolve(strict=True)
        if self.prefix == Path("/") or ":" in str(self.prefix):
            raise Error("--prefix must be a separate unpacked package tree without colons")
        self.usr = self.prefix / "usr"
        self.pg = self.usr / "lib/postgresql/16"
        self.share = self.usr / "share"
        arch = sysconfig.get_config_var("MULTIARCH")
        libs = [self.usr / "lib" / arch, self.prefix / "lib" / arch,
                self.usr / "lib", self.prefix / "lib", self.pg / "lib"]
        # Do not inherit connections, passwords, login files, preload flags or PATH.
        self.env = {
            "HOME": str(work), "TMPDIR": str(sockets), "LC_ALL": "C.UTF-8", "TZ": "UTC",
            "PATH": f"{self.pg}/bin:{self.usr}/bin:{self.usr}/sbin:/usr/bin:/bin",
            "LD_LIBRARY_PATH": ":".join(map(str, libs)), "PGPASSFILE": str(work / ".no-pgpass"),
            "PGSYSCONFDIR": str(work), "PGCLIENTENCODING": "UTF8",
            "MYSQL_HISTFILE": "/dev/null", "REDISCLI_HISTFILE": "/dev/null",
        }
        self.parent = os.getpid()
        self.libc = ctypes.CDLL(None)

    def binary(self, path):
        # Keep argv[0] intact: redis-server may be a multi-call binary symlink.
        if not path.resolve(strict=True).is_relative_to(self.prefix) or not os.access(path, os.X_OK):
            raise Error(f"missing or external executable: {path}")
        return str(path)

    def child_setup(self):
        # Linux PR_SET_PDEATHSIG, including the race where the parent already died.
        if self.libc.prctl(1, signal.SIGKILL, 0, 0, 0) or os.getppid() != self.parent:
            os._exit(125)

    def start(self, args, log, server=False):
        checkpoint()
        return sp.Popen(args, cwd=self.work, env=self.env, start_new_session=True,
                        preexec_fn=self.child_setup, stderr=log,
                        stdin=sp.DEVNULL if server else sp.PIPE,
                        stdout=log if server else sp.PIPE)

    @staticmethod
    def stop(proc, sig=signal.SIGTERM):
        if proc.poll() is not None:
            return
        # Only this unreaped child's own session; never trust a PID file or pkill.
        try:
            os.killpg(proc.pid, sig)
        except ProcessLookupError:
            proc.wait()
            return
        try:
            proc.wait(timeout=15)
        except sp.TimeoutExpired:
            try:
                os.killpg(proc.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            proc.wait()
            raise Error(f"{Path(proc.args[0]).name}: forced shutdown")

    def command(self, args, log, data=b"", *, probe=False, timeout=60):
        proc = self.start(args, log)
        try:
            deadline = time.monotonic() + timeout
            while True:
                checkpoint()
                try:
                    out, _ = proc.communicate(data, timeout=0.5)
                    break
                except sp.TimeoutExpired:
                    data = None
                    if time.monotonic() >= deadline:
                        raise Error(f"{Path(args[0]).name}: timed out")
            if proc.returncode:
                if probe:
                    return b""
                raise Error(f"{Path(args[0]).name}: exit {proc.returncode}; see {log.name}")
            return out
        finally:
            self.stop(proc)

    def serve(self, args, sock, log, ready, action, sig=signal.SIGTERM):
        proc = self.start(args, log, server=True)
        try:
            deadline = time.monotonic() + 60
            while proc.poll() is None and time.monotonic() < deadline:
                checkpoint()
                if sock.is_socket() and ready():
                    result = action()
                    if proc.poll() is not None:
                        break
                    return result
                time.sleep(0.1)
            raise Error(f"server failed to stay ready; see {log.name}")
        finally:
            self.stop(proc, sig)
            if proc.returncode != 0 and sys.exc_info()[0] is None:
                raise Error(f"unclean shutdown ({proc.returncode}); see {log.name}")

    def sql(self, engine, directory, log, version, dump):
        if engine == "postgresql":
            pg = self.pg / "bin"
            init = self.binary(pg / "initdb")
            postgres = self.binary(pg / "postgres")  # initdb also invokes this sibling
            self.command([init, "-D", directory, "-L", self.share / "postgresql/16",
                          "-U", "fixture", "--locale=C", "--encoding=UTF8", "--auth-local=trust",
                          "--auth-host=reject", "--no-sync", "--no-instructions"], log)
            check = (b"SELECT current_setting('server_version_num')::int / 10000 = 16 "
                     b"AND current_setting('listen_addresses') = '';\n", b"t")
            sock = self.sockets / ".s.PGSQL.55432"
            server = [postgres, "-D", directory, "-h", "", "-p", "55432",
                      "-k", self.sockets, "-c", "unix_socket_permissions=0700", "-c", "shared_buffers=8MB",
                      "-c", "max_connections=10", "-c", "autovacuum=off", "-c", "jit=off"]
            client = [self.binary(pg / "psql"), "-X", "-w", "-qAt", "-F", "\t", "-v", "ON_ERROR_STOP=1",
                      "-h", self.sockets, "-p", "55432", "-U", "fixture", "-d", "postgres"]
        else:
            # No system grant DB or distro install scripts. InnoDB creates its own files.
            private(directory, "mysql", fresh=True)
            share = self.share / "mysql"
            check = (b"SELECT VERSION() LIKE '10.11.%MariaDB%' AND @@global.skip_networking = 1;\n", b"1")
            sock = self.sockets / "m.sock"
            server = [self.binary(self.usr / "sbin/mariadbd"), "--no-defaults", f"--basedir={self.usr}",
                      f"--datadir={directory}", f"--lc-messages-dir={share}", f"--character-sets-dir={share}/charsets",
                      f"--plugin-dir={self.usr}/lib/mysql/plugin", f"--tmpdir={self.sockets}",
                      f"--pid-file={self.sockets}/m.pid", f"--socket={sock}", "--skip-networking",
                      "--skip-grant-tables", "--skip-name-resolve", "--skip-log-bin", "--local-infile=0",
                      "--character-set-server=utf8mb4", "--max-connections=10", "--innodb-buffer-pool-size=16M",
                      "--innodb-log-file-size=8M", "--aria-pagecache-buffer-size=4M", "--key-buffer-size=2M"]
            client = [self.binary(self.usr / "bin/mariadb"), "--no-defaults", "--protocol=socket",
                      f"--socket={sock}", "--user=fixture", "--skip-reconnect", "--local-infile=0",
                      "--default-character-set=utf8mb4", "--batch", "--raw", "--skip-column-names", "--binary-mode"]

        def query(data, probe=False):
            return self.command(client, log, data, probe=probe, timeout=5 if probe else 60)

        def populate():
            if query(check[0]).strip() != check[1]:
                raise Error(f"{engine}: wrong server version or networking enabled")
            sql = dump if dump is not None else seed_sql(engine, version)
            if engine == "mariadb":
                sql = b"CREATE DATABASE fixture CHARACTER SET utf8mb4;\nUSE fixture;\n" + sql
                query(sql)
                client.append("fixture")
            else:
                query(sql)
            return snapshot(engine, query, version)

        return self.serve(server, sock, log, lambda: query(b"SELECT 1;\n", True).strip() == b"1",
                          populate, signal.SIGINT if engine == "postgresql" else signal.SIGTERM)

    def redis(self, directory, log, version, dump):
        rdb = directory / "dump.rdb"
        if dump is not None:
            write_new(rdb, dump)
        sock = self.sockets / "r.sock"
        server = [self.binary(self.usr / "bin/redis-server"), "--port", "0", "--unixsocket", sock,
                  "--unixsocketperm", "700", "--dir", directory, "--dbfilename", "dump.rdb",
                  "--daemonize", "no", "--pidfile", self.sockets / "r.pid", "--appendonly", "no", "--save", "", "--databases", "1"]
        client = [self.binary(self.usr / "bin/redis-cli"), "-s", sock, "--raw", "-e"]

        def commands(lines):
            return self.command(client, log, (lines + "\n").encode()).decode().splitlines()

        def populate():
            info = commands("INFO server")
            if "tcp_port:0" not in info or not any(s.startswith("redis_version:7.") for s in info):
                raise Error("Redis: wrong server version or networking enabled")
            if dump is None:
                commands('MULTI\nSET version v1\nHSET account city 杭州 balance 8750\n'
                         'RPUSH items "Café 茶杯 ☕"\nEXEC')
                if version == "v2":
                    commands('MULTI\nSET version v2\nHSET account city "Zürich 苏黎世" balance 6450\n'
                             'RPUSH items "备份盘 💾"\nEXEC')
            if commands("MULTI\nSET version rollback\nDISCARD") != ["OK", "QUEUED", "OK"]:
                raise Error("Redis DISCARD failed")
            rows, purchases = expected(version)
            want = ["3", version, "2", rows[0][1], str(rows[0][2]), *[r[1] for r in purchases]]
            got = commands("DBSIZE\nGET version\nHLEN account\nHMGET account city balance\nLRANGE items 0 -1")
            if got != want or commands("TTL version\nTTL account\nTTL items") != ["-1"] * 3:
                raise Error("Redis business data or transaction mismatch")
            if dump is None and commands("SAVE") != ["OK"]:
                raise Error("Redis SAVE failed")
            return read_file(rdb)

        return self.serve(server, sock, log,
                          lambda: self.command(client + ["PING"], log, probe=True, timeout=5).strip() == b"PONG",
                          populate)


def parse_args():
    common = argparse.ArgumentParser(add_help=False, argument_default=argparse.SUPPRESS)
    common.add_argument("--prefix", type=Path, help="unpacked .deb root (AUTO_BACKUP_DR_PREFIX)")
    common.add_argument("--root", type=Path, help="private fixture root (AUTO_BACKUP_DR_ROOT)")
    common.add_argument("--tag", help="fresh run name; defaults to a unique name")
    parser = argparse.ArgumentParser(description=__doc__, parents=[common])
    commands = parser.add_subparsers(dest="mode", required=True)
    seed = commands.add_parser("seed", parents=[common], help="create data and export a snapshot")
    seed.add_argument("version", choices=VERSIONS)
    verify = commands.add_parser("verify", parents=[common], help="restore a snapshot into fresh databases")
    verify.add_argument("--dumps", type=Path, required=True, help="directory containing manifest.json")
    verify.add_argument("--expect", choices=VERSIONS, help="require this business version")
    args = parser.parse_args()
    args.prefix = getattr(args, "prefix", Path(os.environ.get("AUTO_BACKUP_DR_PREFIX", DEFAULT_PREFIX)))
    args.root = getattr(args, "root", Path(os.environ.get("AUTO_BACKUP_DR_ROOT", DEFAULT_ROOT)))
    args.tag = getattr(args, "tag", f"{getattr(args, 'version', args.mode)}-{secrets.token_hex(6)}")
    if (not 1 <= len(args.tag) <= 48 or not args.tag.isascii() or not args.tag[0].isalnum()
            or not all(c.isalnum() or c in "-_" for c in args.tag)):
        parser.error("--tag must match [A-Za-z0-9][A-Za-z0-9_-]{0,47}")
    return args


def main():
    args = parse_args()
    if not sys.platform.startswith("linux") or 0 in (os.getuid(), os.geteuid()) or os.getuid() != os.geteuid():
        raise Error("run as a dedicated, unprivileged Linux account")
    os.umask(0o077)
    for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
        signal.signal(sig, interrupted)
    seed = args.mode == "seed"
    if seed:
        version, files = args.version, {}
    else:
        version, files = load(args.dumps, args.expect)
    root = args.root.absolute()
    if root == Path("/") or root.resolve() != root:
        raise Error("use a real, non-symlink fixture root")
    if not seed and (root / "databases").is_relative_to(args.dumps.resolve()):
        raise Error("verify work area must be outside --dumps")
    root.mkdir(mode=0o700, exist_ok=True)
    st = root.stat()
    if st.st_uid not in (0, os.geteuid()) or st.st_mode & 0o022:
        raise Error("fixture root must be owned by root or this account and not group/world writable")
    databases = private(root, "databases")
    if seed:
        dumps = private(root, "dumps")
        if os.path.lexists(dumps / args.tag):
            raise Error(f"snapshot already exists: {dumps / args.tag}")
    work = private(databases, args.tag, fresh=True)
    if seed:
        output = private(dumps, args.tag, fresh=True)
    # Only these randomly allocated, private temporary trees are auto-removed.
    # No cleanup ever targets --dumps, --root, a tag, or a pre-existing directory.
    with tempfile.TemporaryDirectory(prefix=".sock-", dir=databases) as tmp:
        sockets = Path(tmp)
        if len(os.fsencode(sockets / ".s.PGSQL.55432")) >= 108 or "," in tmp:
            raise Error("choose a shorter --root without commas for Unix sockets")
        rt = Runtime(args.prefix, work, sockets)
        for engine, name in zip(("postgresql", "mariadb", "redis"), FILES):
            checkpoint()
            area = (nullcontext(private(work, engine, fresh=True)) if seed else
                    tempfile.TemporaryDirectory(prefix=f".{engine}-", dir=work))
            with area as directory, (work / f"{engine}.log").open("xb") as log:
                inputs = (Path(directory), log, version, files.get(name))
                result = rt.redis(*inputs) if engine == "redis" else rt.sql(engine, *inputs)
                if seed:
                    files[name] = result
                elif result != files[name]:
                    raise Error(f"{engine}: restored snapshot mismatch")
    checkpoint()
    if seed:
        for name, data in files.items():
            write_new(output / name, data)
        # The manifest is the completion marker. Partial tags are never reused.
        write_new(output / "manifest.json", (json.dumps(manifest(version, files), indent=2) + "\n").encode())
    print(f"OK {args.mode} {version} tag={args.tag} postgresql=ok mariadb=ok redis=ok"
          + (f" dumps={output}" if seed else ""))


if __name__ == "__main__":
    try:
        main()
    except (Error, OSError, ValueError, sp.SubprocessError) as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        sys.exit(128 + STOP if STOP else 1)
