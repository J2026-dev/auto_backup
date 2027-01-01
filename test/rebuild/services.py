#!/usr/bin/env python3
"""Synthetic SQLite, Git, HTTPS and config fixtures. Use only in isolated labs."""
import argparse
from functools import partial
import hashlib
from http.client import HTTPSConnection
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import shutil
import sqlite3
import ssl
import subprocess
import tempfile
import threading


def git(path, *args, input=None):
    env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL="/dev/null")
    return subprocess.check_output(["git", "--git-dir=" + str(path), *args], input=input, env=env).strip()


def sqlite_assert(path, expected):
    db = sqlite3.connect(f"{path.as_uri()}?mode=ro&immutable=1", uri=True)
    try:
        assert db.execute("pragma integrity_check").fetchone() == ("ok",)
        assert db.execute("select name,cents from orders order by id").fetchall() == expected
    finally:
        db.close()


def expected(version):
    return [("北京", 1200)] + ([("Zürich", 345)] if version == "v2" else [])


def seed(root, version):
    root.mkdir(mode=0o700)
    name = root / "site"
    name.mkdir()
    (name / "index.html").write_bytes(("<h1>恢复 " + version + "</h1>\n").encode())
    (name / "blob.bin").write_bytes(hashlib.shake_256(version.encode()).digest(2_097_152))
    (root / "service.json").write_text(json.dumps({"port": 0, "bind": "127.0.0.1", "version": version, "tls": True}), encoding="utf-8")
    pki = root / "pki"; pki.mkdir(mode=0o700)
    subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "7", "-subj", "/CN=abm01.invalid", "-addext", "subjectAltName=IP:127.0.0.1", "-keyout", str(pki / "test.key"), "-out", str(pki / "test.crt")], check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    assert (pki / "test.key").stat().st_mode & 0o777 == 0o600
    git_dir = root / "git.git"
    git(git_dir, "init", "--bare", "--initial-branch=main")
    obj = git(git_dir, "hash-object", "-w", "--stdin", input=f"matrix repository {version}\n".encode())
    tree = git(git_dir, "mktree", input=b"100644 blob " + obj + b"\tREADME.txt\n")
    head = git(git_dir, "-c", "user.name=Matrix", "-c", "user.email=matrix@example.invalid", "commit-tree", tree.decode(), "-m", "synthetic commit")
    git(git_dir, "update-ref", "refs/heads/main", head.decode())
    git(git_dir, "update-ref", "refs/tags/recovery-point", head.decode())
    with tempfile.TemporaryDirectory(prefix="matrix-sqlite-") as run:
        src = Path(run) / "online.db"
        conn = sqlite3.connect(src)
        assert conn.execute("pragma journal_mode=wal").fetchone() == ("wal",)
        conn.execute("pragma wal_autocheckpoint=0")
        conn.execute("create table orders (id integer primary key, name text not null, cents integer not null)")
        conn.commit()
        conn.execute("pragma wal_checkpoint(truncate)")
        conn.executemany("insert into orders(name,cents) values(?,?)", expected(version)); conn.commit()
        conn.execute("insert into orders(name,cents) values('rollback',99999)"); conn.rollback()
        assert (Path(run) / "online.db-wal").stat().st_size > 0
        shutil.copyfile(src, root / "unsafe-main-only.sqlite")
        dest = sqlite3.connect(root / "online-backup.sqlite")
        conn.backup(dest)
        dest.execute("pragma journal_mode=delete"); dest.close(); conn.close()
    print("RESULT SEEDED sqlite-wal git https", version)


def verify(root, version):
    sqlite_assert(root / "online-backup.sqlite", expected(version))
    sqlite_assert(root / "unsafe-main-only.sqlite", [])
    print("SQLite consistent online export verified; negative control copying only the live DB loses committed WAL rows")
    git_dir = root / "git.git"
    git(git_dir, "fsck", "--full", "--strict")
    assert git(git_dir, "rev-parse", "main") == git(git_dir, "rev-parse", "recovery-point")
    assert git(git_dir, "show", "main:README.txt") == f"matrix repository {version}".encode()
    print("Git objects, branch, tag and file verified")
    cfg = json.loads((root / "service.json").read_text(encoding="utf-8"))
    assert cfg == {"port": 0, "bind": "127.0.0.1", "version": version, "tls": True}
    pki = root / "pki"
    assert (pki / "test.key").stat().st_mode & 0o777 == 0o600
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    tls.load_cert_chain(pki / "test.crt", pki / "test.key")
    with ThreadingHTTPServer((cfg["bind"], cfg["port"]), partial(SimpleHTTPRequestHandler, directory=root / "site")) as server:
        server.socket = tls.wrap_socket(server.socket, server_side=True)
        thread = threading.Thread(target=server.serve_forever, daemon=True); thread.start()
        try:
            for name, data in {"/": ("<h1>恢复 " + version + "</h1>\n").encode(), "/blob.bin": hashlib.shake_256(version.encode()).digest(2_097_152)}.items():
                client = HTTPSConnection("127.0.0.1", server.server_port, timeout=5, context=ssl.create_default_context(cafile=pki / "test.crt"))
                client.request("GET", name)
                r = client.getresponse(); assert r.status == 200 and r.read() == data; client.close()
        finally:
            server.shutdown(); thread.join()
    print("RESULT VERIFIED sqlite-wal git https", version)


if __name__ == "__main__":
    os.umask(0o077)
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("action", choices=("seed", "verify"))
    p.add_argument("directory", type=Path)
    p.add_argument("version", choices=("v1", "v2"))
    a = p.parse_args()
    (seed if a.action == "seed" else verify)(a.directory.resolve(), a.version)
