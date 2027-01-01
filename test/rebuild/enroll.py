#!/usr/bin/env python3
"""Enroll an isolated Agent using a private JSON file, not a CLI token."""
import json
import os
from pathlib import Path
import ssl
import sys
from urllib.request import HTTPSHandler, ProxyHandler, Request, build_opener

server, enrollment, destination, *ca = sys.argv[1:]
os.umask(0o077)
assert server.startswith("https://") or server.startswith("http://127.0.0.1:")
body = json.loads(Path(enrollment).read_text())
body["system_info"] = json.dumps({"hostname": "auto-backup-matrix", "os": "linux", "arch": "amd64", "agent_version": "v0.1.1"})
http = build_opener(ProxyHandler({}), HTTPSHandler(context=ssl.create_default_context(cafile=ca[0] if ca else None)))
with http.open(Request(server + "/api/agent/enroll", data=json.dumps(body).encode(), headers={"Content-Type": "application/json"}), timeout=20) as response:
    result = json.load(response)["data"]
with Path(destination).open("x") as f:
    # JSON is valid YAML for these simple config fields.
    json.dump({"server": server, "agent_id": result["agent_id"], "agent_token": result["agent_token"], "auto_update": False}, f)
print("Agent enrolled and config restricted to its own directory")
