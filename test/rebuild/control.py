#!/usr/bin/env python3
"""Test-machine controller for isolated auto_backup WebDAV DR runs."""
import argparse
import http.cookiejar
import json
import os
from pathlib import Path
import re
import secrets
import time
from urllib.error import HTTPError
from urllib.request import HTTPCookieProcessor, ProxyHandler, Request, build_opener


class Master:
    def __init__(self, port):
        self.base = f"http://127.0.0.1:{port}/api/"
        self.http = build_opener(ProxyHandler({}), HTTPCookieProcessor(http.cookiejar.CookieJar()))
        self.csrf = ""

    def call(self, endpoint, data=None, *, method=None, raw=False, multipart=None):
        headers = {"Accept": "application/json"}
        if self.csrf:
            headers["X-CSRF-Token"] = self.csrf
        if data is not None:
            headers["Content-Type"] = "application/json"
            data = json.dumps(data).encode()
        if multipart is not None:
            boundary = secrets.token_hex(16)
            headers["Content-Type"] = "multipart/form-data; boundary=" + boundary
            data = (f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="backup.zip"\r\n'
                    'Content-Type: application/zip\r\n\r\n').encode() + multipart + f'\r\n--{boundary}--\r\n'.encode()
        try:
            with self.http.open(Request(self.base + endpoint, data, headers, method=method), timeout=85) as response:
                if raw:
                    return response.read()
                result = json.load(response)
        except HTTPError as err:
            # Server error details may contain provider information; do not echo.
            raise RuntimeError(f"{endpoint}: HTTP {err.code}") from None
        if isinstance(result, dict) and result.get("ok") is False:
            raise RuntimeError(f"{endpoint}: rejected")
        return result.get("data", result) if isinstance(result, dict) else result

    def login(self, creds):
        auth = self.call("auth/login", creds)
        check = self.call("auth/check")
        assert check["authenticated"]
        self.csrf = check.get("csrf_token") or auth["csrf_token"]

    def wait(self, command, name):
        for _ in range(600):
            tasks = self.call("tasks?limit=100")
            task = next((t for t in tasks if t.get("command_id") == command), None)
            if task and task["status"] not in {"pending", "queued", "running", "dispatched", "sent"}:
                safe = {k: task.get(k) for k in ("command_id", "status", "snapshot_id", "duration_ms", "repo_size")}
                print(name, json.dumps(safe), flush=True)
                if task["status"] not in {"success", "succeeded", "completed"}:
                    error = task.get("error_log") or ""
                    codes = re.findall(r"\b(?:exit status \d+|timeout|permission denied|not found|read-only|locked|[45]\d{2})\b", error, re.I)[:8]
                    raise RuntimeError(f"{name} failed ({', '.join(codes)})")
                return task
            time.sleep(2)
        raise TimeoutError(name)


def save(path, data):
    with path.open("x") as f:
        json.dump(data, f)
        f.write("\n")


def read(path):
    return json.loads(path.read_text())


def main():
    os.umask(0o077)
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--port", type=int, default=28080)
    parser.add_argument("--state", type=Path, default=Path("/var/lib/abm01"))
    parser.add_argument("op", choices="init node policy backup check restore export upload confirm recovered refresh".split())
    parser.add_argument("args", nargs="*")
    cfg = parser.parse_args(); state = cfg.state; wire = state / "wire"
    m = Master(cfg.port)
    op, args = cfg.op, cfg.args
    if op == "init":
        bootstrap = (state / "master/bootstrap.token").read_text().strip()
        assert not m.call("auth/check")["initialized"]
        creds = {"username": "matrix-dr", "password": secrets.token_urlsafe(32)}
        save(wire / "admin.json", creds)
        m.call("auth/init", {**creds, "bootstrap_token": bootstrap})
        m.login(creds)
        storage = m.call("storage", {"name": "Matrix isolated WebDAV", "rclone_type": "webdav", "rclone_config": read(wire / "dav.json")})
        probe = m.call(f"storage/{storage['id']}/test", {"verify_write": True})
        assert probe["ok"], "WebDAV write verification failed"
        save(wire / "repo.json", {"storage": storage["id"], "repo": "auto-backup-matrix/r01-" + secrets.token_hex(10), "password": secrets.token_urlsafe(36)})
        print("Fresh Master and dedicated WebDAV repository initialized; read/write probe passed")
        return
    m.login(read(wire / "admin.json"))
    if op == "node":
        label, = args
        assert re.fullmatch("[a-z0-9-]+", label)
        node = m.call("agents", {"name": "Matrix " + label})
        save(wire / (label + ".json"), {"id": node["id"]})
        save(wire / (label + ".enroll.json"), {"enroll_token": node["enroll_token"]})
        print("Enrollment created for", label)
        return
    if op == "export":
        label, = args
        blob = m.call("system/export", raw=True)
        assert blob[:2] == b"PK"
        with (wire / (label + ".zip")).open("xb") as f:
            f.write(blob)
        print("Master backup ZIP", len(blob), "bytes")
        return
    if op == "upload":
        label, = args
        info = m.call("system/import", multipart=(wire / (label + ".zip")).read_bytes())
        assert info["valid"], "invalid Master archive"
        print("Master archive validated by import API")
        return
    if op == "confirm":
        m.call("system/import/confirm", {})
        print("Master import confirmed; restart required")
        return
    repo = read(wire / "repo.json")
    label, *extra = args
    a = read(wire / (label + ".json"))["id"]
    endpoint = f"agents/{a}/"
    if op == "policy":
        for _ in range(45):
            if any(agent["id"] == a and agent["status"] == "online" for agent in m.call("agents")):
                break
            time.sleep(1)
        else:
            raise TimeoutError("agent online")
        assert extra and all(v.startswith("/") for v in extra)
        policy = m.call("policies", dict(agent_id=a, storage_id=repo["storage"], repo_path=repo["repo"], restic_password=repo["password"], backup_dirs=extra, exclude_patterns=["*.ab-ignore"], schedule="47 13 29 12 *", retention={"keep_last": 20}, timeout_hours=2))
        for _ in range(80):
            if any(x["id"] == policy["id"] and x.get("synced") for x in m.call("policies")):
                print("Policy acknowledged", label, len(extra), "sources")
                return
            time.sleep(1)
        raise TimeoutError("policy acknowledgment")
    if op == "recovered":
        wanted = {read(wire / f"{name}.task.json")["snapshot_id"] for name in extra}
        snapshots = {r["snapshot_id"] for r in m.call(endpoint + "snapshots")}
        assert wanted and wanted.issubset(snapshots), (len(snapshots), len(wanted))
        assert any(p["agent_id"] == a and p["storage_id"] == repo["storage"] for p in m.call("policies"))
        assert any(r["id"] == repo["storage"] for r in m.call("storage"))
        print("Recovered Master in new directory: administrator login, policy, storage and", len(wanted), "snapshot records verified")
        return
    if op == "refresh":
        m.call(endpoint + "snapshots/refresh", {})
        snaps = {r["snapshot_id"] for r in m.call(endpoint + "snapshots")}
        print("Replacement Agent repository snapshots", len(snaps))
        assert {read(wire / f"{name}.task.json")["snapshot_id"] for name in extra}.issubset(snaps)
        return
    if op == "backup":
        name, = extra
        data = {}
        action = "backup-now"
    elif op == "check":
        name, = extra
        data = {"operation": "check"}
        action = "maintenance"
    else:
        name, snapshot, dest, *includes = extra
        task = read(wire / f"{snapshot}.task.json")
        data = {"snapshot_id": task["snapshot_id"], "target_path": dest, "include_paths": includes}
        action = "restore"
    result = m.call(endpoint + action, data)
    save(wire / f"{name}.command.json", result)
    task = m.wait(result["command_id"], name)
    save(wire / f"{name}.task.json", {k: task.get(k) for k in ("command_id", "status", "snapshot_id", "duration_ms", "repo_size")})


if __name__ == "__main__":
    main()
