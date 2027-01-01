#!/usr/bin/env python3
"""Canonical inventory of selected synthetic sources, never following symlinks."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import stat
import sys


SOURCES = ("var/lib/abm01/seed", "etc/abm01-fixture", "srv/abm01-fixture", "usr/local/bin/abm01-fixture")


def collect(root, exclude=True):
    entries = {}
    inodes = {}
    for selected in SOURCES:
        start = root / selected
        if not start.is_dir() or start.is_symlink():
            raise ValueError(f"missing or unsafe source: {selected}")
        pending = [start]
        while pending:
            entry = pending.pop()
            if exclude and entry.name.endswith(".ab-ignore"):
                continue
            logical = entry.relative_to(root).as_posix()
            st = entry.lstat()
            data = dict(mode=stat.S_IMODE(st.st_mode), uid=st.st_uid, gid=st.st_gid, mtime_ns=st.st_mtime_ns)
            if stat.S_ISDIR(st.st_mode):
                data.update(kind="dir")
                pending.extend(sorted(entry.iterdir(), reverse=True))
            elif stat.S_ISLNK(st.st_mode):
                data.update(kind="link", value=os.readlink(entry))
            elif stat.S_ISREG(st.st_mode):
                with entry.open("rb") as f:
                    h = hashlib.sha256()
                    for chunk in iter(lambda: f.read(1024 * 1024), b""):
                        h.update(chunk)
                data.update(kind="file", length=st.st_size, sha256=h.hexdigest())
                if st.st_nlink > 1:
                    inodes.setdefault((st.st_dev, st.st_ino), []).append(logical)
            else:
                raise ValueError(f"unexpected synthetic file kind at {logical}")
            # Only explicitly configured synthetic user attributes, never export
            # kernel labels or credentials from the host's real configuration.
            attrs = [name for name in os.listxattr(entry, follow_symlinks=False) if name.startswith("user.")]
            if attrs:
                data["xattrs"] = {name: os.getxattr(entry, name, follow_symlinks=False).hex() for name in attrs}
            entries[logical] = data
    for group in inodes.values():
        if len(group) > 1:
            for logical in group:
                entries[logical]["hardlink_group"] = sorted(group)
    return entries


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("action", choices=("seed", "verify"))
    p.add_argument("root", type=Path)
    p.add_argument("manifest", type=Path)
    a = p.parse_args()
    actual = collect(a.root, exclude=a.action == "seed")
    if a.action == "seed":
        with a.manifest.open("x") as f:
            json.dump(actual, f, sort_keys=True, ensure_ascii=True)
        print("Manifest entries:", len(actual))
        return
    expected = json.loads(a.manifest.read_text())
    diffs = []
    for k in sorted(expected.keys() | actual.keys()):
        if k not in expected or k not in actual:
            diffs.append((k, "missing" if k not in actual else "unexpected"))
            continue
        different = [f for f in sorted(expected[k].keys() | actual[k].keys()) if expected[k].get(f) != actual[k].get(f)]
        if different:
            diffs.append((k, ",".join(different)))
    print("Manifest entries expected/restored:", len(expected), len(actual), "Mismatches:", len(diffs))
    for path, reason in diffs[:25]:
        print("MISMATCH", path, reason)
    sys.exit(bool(diffs))


if __name__ == "__main__":
    main()
