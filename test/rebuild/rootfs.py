#!/usr/bin/env python3
"""Bounded synthetic Linux root filesystem fixture; never install its contents.

Exit 1 means verify demonstrated a required mismatch. On exit 0, automation
must check the final RESULT line: SEEDED, VERIFIED, INCONCLUSIVE, or ERROR.
OBS lines describe non-promised metadata and do not affect the result.
"""

import errno
import json
import os
import stat
import subprocess
import sys
from contextlib import ExitStack, contextmanager


MTIME_NS = 1_700_000_000_000_000_000
APP = "root/usr/local/bin/rootfs-fixture"
CONFIG = "root/etc/rootfs-fixture/app.conf"
STATE = "root/var/lib/rootfs-fixture/state.bin"
HARDLINK = "root/opt/rootfs-fixture/state-copy.bin"
SPARSE = "root/var/lib/rootfs-fixture/sparse.bin"
OBSERVATIONS = "seed-observations.json"
XATTR = "user.rootfs_fixture"
XATTR_VALUE = b"synthetic\x00v1"
SPARSE_SIZE = 1024 * 1024
EXTENTS = ((4096, b"fixture-head\x00"), (SPARSE_SIZE - 8192, b"fixture-tail\xff"))

DIRECTORIES = {
    "root": 0o755,
    "root/etc": 0o755,
    "root/etc/rootfs-fixture": 0o755,
    "root/etc/systemd": 0o755,
    "root/etc/systemd/system": 0o755,
    "root/var": 0o755,
    "root/var/lib": 0o755,
    "root/var/lib/rootfs-fixture": 0o750,
    "root/usr": 0o755,
    "root/usr/local": 0o755,
    "root/usr/local/bin": 0o755,
    "root/opt": 0o755,
    "root/opt/rootfs-fixture": 0o755,
    "root/srv": 0o755,
    "root/srv/rootfs-fixture": 0o755,
}

APP_BYTES = br'''#!/bin/sh
set -eu
[ "$#" -eq 1 ] && [ "$1" = "--self-test" ] || exit 64
IFS= read -r setting || exit 65
case "$setting" in
    site=synthetic-recovery) printf '%s\n' 'rootfs-fixture: synthetic-recovery' ;;
    *) exit 65 ;;
esac
'''
CONFIG_BYTES = b"site=synthetic-recovery\n"
STATE_BYTES = bytes(range(256)) * 8 + b"\x00\xffrootfs-state\n"
FILES = {
    "root/RECOVERY.txt": (0o644, b"Synthetic root filesystem. Do not install.\n"),
    "root/.fixture-marker": (0o600, b"rootfs-fixture-v1\n"),
    CONFIG: (0o644, CONFIG_BYTES),
    APP: (0o755, APP_BYTES),
    STATE: (0o600, STATE_BYTES),
    "root/srv/rootfs-fixture/empty": (0o644, b""),
    "root/srv/rootfs-fixture/r\u00e9cup\u00e9ration-\u6062\u590d.txt": (
        0o644, "R\u00e9cup\u00e9ration / \u6062\u590d\n".encode("utf-8")
    ),
    "root/etc/systemd/system/rootfs-fixture.service": (0o644, b"""[Unit]
Description=Synthetic root filesystem fixture (do not install)

[Service]
Type=oneshot
ExecStart=/usr/local/bin/rootfs-fixture --self-test
StandardInput=file:/etc/rootfs-fixture/app.conf
DynamicUser=yes
NoNewPrivileges=yes
ProtectSystem=strict
PrivateTmp=yes
PrivateNetwork=yes
"""),
}
SYMLINKS = {
    "root/etc/rootfs-fixture/current.conf": "app.conf",
    "root/srv/rootfs-fixture/state.bin": "../../var/lib/rootfs-fixture/state.bin",
}


def directory_flags():
    return os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW


@contextmanager
def fixture_directory(path, create=False):
    # Anchor each component, including the caller-supplied path, without
    # following symlinks. Nothing is created except the final directory.
    parts = os.path.abspath(path).split("/")[1:]
    if not any(parts):
        raise ValueError("the host root cannot be a fixture directory")
    with ExitStack() as stack:
        fd = os.open("/", directory_flags())
        stack.callback(os.close, fd)
        for i, part in enumerate(parts):
            if not part:
                continue
            if create and i == len(parts) - 1:
                try:
                    os.mkdir(part, 0o700, dir_fd=fd)
                except FileExistsError:
                    pass
            fd = os.open(part, directory_flags(), dir_fd=fd)
            stack.callback(os.close, fd)
        yield fd


def parent(dirs, path):
    folder, _, name = path.rpartition("/")
    return dirs.get(folder), name


def set_metadata(fd, mode):
    os.fchmod(fd, mode)
    os.utime(fd, ns=(MTIME_NS, MTIME_NS))


@contextmanager
def new_file(dirs, path):
    folder, name = parent(dirs, path)
    fd = os.open(name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW,
                 0o600, dir_fd=folder)
    with os.fdopen(fd, "wb") as stream:
        yield stream


def write_file(dirs, path, mode, data):
    with new_file(dirs, path) as stream:
        stream.write(data)
        stream.flush()
        set_metadata(stream.fileno(), mode)


def errname(exc):
    return errno.errorcode.get(exc.errno, str(exc.errno))


def xattr_unavailable(exc):
    if exc.errno in (errno.ENOTSUP, errno.EOPNOTSUPP, errno.ENOSYS):
        return "unsupported"
    return "unavailable:" + errname(exc)


def seed(base):
    with os.scandir(base) as entries:
        if next(entries, None) is not None:
            raise ValueError("seed directory must be empty")
    dirs = {"": base}
    # Keep creation usable under a restrictive caller umask. Only newly
    # created entries are chmod'ed; the caller's container is left alone.
    with ExitStack() as stack:
        for path in DIRECTORIES:
            folder, name = parent(dirs, path)
            os.mkdir(name, 0o700, dir_fd=folder)
            fd = os.open(name, directory_flags(), dir_fd=folder)
            stack.callback(os.close, fd)
            dirs[path] = fd
        for path, (mode, data) in FILES.items():
            write_file(dirs, path, mode, data)
        with open_regular(dirs, STATE) as fd:
            try:
                os.setxattr(fd, XATTR, XATTR_VALUE)
                xattr = "present"
            except OSError as exc:
                xattr = xattr_unavailable(exc)
        src, src_name = parent(dirs, STATE)
        dst, dst_name = parent(dirs, HARDLINK)
        os.link(src_name, dst_name, src_dir_fd=src, dst_dir_fd=dst,
                follow_symlinks=False)
        for path, target in SYMLINKS.items():
            folder, name = parent(dirs, path)
            os.symlink(target, name, dir_fd=folder)
        with new_file(dirs, SPARSE) as stream:
            stream.truncate(SPARSE_SIZE)
            for offset, data in EXTENTS:
                stream.seek(offset)
                stream.write(data)
            stream.flush()
            set_metadata(stream.fileno(), 0o640)
            allocated = os.fstat(stream.fileno()).st_blocks * 512
        for path, mode in reversed(list(DIRECTORIES.items())):
            set_metadata(dirs[path], mode)
        observations = {"xattr": xattr, "sparse_allocated_bytes": allocated}
        write_file(dirs, OBSERVATIONS, 0o644,
                   (json.dumps(observations, sort_keys=True) + "\n").encode("ascii"))
    print(f"OBS xattr seed={xattr}")
    print(f"OBS sparse logical_bytes={SPARSE_SIZE} seed_allocated_bytes={allocated}")


class WrongKind(Exception):
    """An entry was present but was not the expected filesystem object."""


class PinnedReadError(OSError):
    """The host could not reopen a pinned regular file via procfs."""


@contextmanager
def open_regular(dirs, path):
    folder, name = parent(dirs, path)
    # Pin without opening the underlying object for I/O. A restored FIFO,
    # device or symlink cannot be read, even if its name is switched later.
    handle = os.open(name, os.O_PATH | os.O_NOFOLLOW, dir_fd=folder)
    try:
        if not stat.S_ISREG(os.fstat(handle).st_mode):
            raise WrongKind("expected regular file")
        try:
            fd = os.open(f"/proc/self/fd/{handle}", os.O_RDONLY)
        except OSError as exc:
            raise PinnedReadError(exc.errno, "cannot read pinned fixture entry via procfs") from exc
        try:
            yield fd
        finally:
            os.close(fd)
    finally:
        os.close(handle)


def read_bounded(fd, limit):
    chunks = bytearray()
    while len(chunks) < limit:
        chunk = os.read(fd, min(65536, limit - len(chunks)))
        if not chunk:
            break
        chunks.extend(chunk)
    return bytes(chunks)


def read_observations(dirs):
    try:
        with open_regular(dirs, OBSERVATIONS) as fd:
            data = read_bounded(fd, 4097)
        if len(data) <= 4096:
            record = json.loads(data)
            if isinstance(record, dict):
                xattr = record.get("xattr")
                allocated = record.get("sparse_allocated_bytes")
                return (xattr if xattr in ("present", "unsupported") else "unknown",
                        allocated if type(allocated) is int and allocated >= 0 else "unknown")
    except (OSError, WrongKind, ValueError, RecursionError):
        pass
    return "unknown", "unknown"


def observe_xattr(fd, source):
    try:
        value = os.getxattr(fd, XATTR)
    except OSError as exc:
        if exc.errno == errno.ENODATA:
            return "lost" if source == "present" else "absent"
        return xattr_unavailable(exc)
    return "present" if value == XATTR_VALUE else "changed"


def report_access(path, exc, mismatch, inconclusive):
    if isinstance(exc, WrongKind):
        mismatch(path, str(exc))
    elif isinstance(exc, PinnedReadError):
        inconclusive(path, f"pinned read failed: {errname(exc)}")
    elif exc.errno in (errno.ENOENT, errno.ENOTDIR, errno.ELOOP):
        mismatch(path, errname(exc))
    else:
        inconclusive(path, errname(exc))


def check_metadata(path, info, mode, mismatch):
    actual = stat.S_IMODE(info.st_mode)
    if actual != mode:
        mismatch(path, f"mode expected={mode:04o} actual={actual:04o}")
    if info.st_mtime_ns != MTIME_NS:
        mismatch(path, f"mtime_ns expected={MTIME_NS} actual={info.st_mtime_ns}")


def verify(base, mismatch, inconclusive):
    dirs = {"": base}
    infos = {}
    app_input = None
    app_source = None
    xattr_source, allocation_source = read_observations(dirs)
    xattr = allocated = "not-checked"
    sparse = bytearray(SPARSE_SIZE)
    for offset, data in EXTENTS:
        sparse[offset:offset + len(data)] = data
    regular = {**FILES, HARDLINK: FILES[STATE], SPARSE: (0o640, bytes(sparse))}
    with ExitStack() as stack:
        for path, mode in DIRECTORIES.items():
            folder, name = parent(dirs, path)
            if folder is None:
                continue
            try:
                fd = os.open(name, directory_flags(), dir_fd=folder)
                stack.callback(os.close, fd)
                check_metadata(path, os.fstat(fd), mode, mismatch)
                dirs[path] = fd
            except OSError as exc:
                report_access(path, exc, mismatch, inconclusive)
        for path, (mode, expected) in regular.items():
            if parent(dirs, path)[0] is None:
                continue
            try:
                with open_regular(dirs, path) as fd:
                    info = infos[path] = os.fstat(fd)
                    check_metadata(path, info, mode, mismatch)
                    if path == STATE:
                        xattr = observe_xattr(fd, xattr_source)
                    if path == SPARSE:
                        allocated = info.st_blocks * 512
                    if info.st_size != len(expected):
                        mismatch(path, f"size expected={len(expected)} actual={info.st_size}")
                        continue
                    actual = read_bounded(fd, len(expected) + 1)
                    if actual != expected:
                        mismatch(path, "content differs")
                    elif path == APP:
                        app_source = actual
                    elif path == CONFIG:
                        app_input = actual
            except (OSError, WrongKind) as exc:
                report_access(path, exc, mismatch, inconclusive)
        for path, target in SYMLINKS.items():
            folder, name = parent(dirs, path)
            if folder is None:
                continue
            try:
                if not stat.S_ISLNK(os.stat(name, dir_fd=folder, follow_symlinks=False).st_mode):
                    mismatch(path, "expected symlink")
                elif os.readlink(name, dir_fd=folder) != target:
                    mismatch(path, f"symlink target differs; expected {target}")
            except OSError as exc:
                report_access(path, exc, mismatch, inconclusive)
        if STATE in infos and HARDLINK in infos:
            if not os.path.samestat(infos[STATE], infos[HARDLINK]):
                mismatch(HARDLINK, f"not hardlinked to {STATE}")
        if app_source is not None and app_input is not None:
            # Never execute an untrusted restored path, especially as root.
            # Run the exact checked script snapshot with the trusted system
            # interpreter and checked config on stdin. Mode is checked above.
            root = dirs["root"]
            try:
                result = subprocess.run(
                    ["/bin/sh", "-c", app_source, APP, "--self-test"],
                    input=app_input, capture_output=True, timeout=5,
                    cwd=f"/proc/self/fd/{root}", pass_fds=(root,),
                    env={"PATH": "/usr/bin:/bin", "LC_ALL": "C"},
                )
            except (OSError, subprocess.TimeoutExpired):
                inconclusive(APP, "isolated interpreter unavailable or timed out")
            else:
                if (result.returncode != 0 or result.stderr
                        or result.stdout != b"rootfs-fixture: synthetic-recovery\n"):
                    mismatch(APP, f"isolated self-test failed; exit={result.returncode}")
                else:
                    print("OK app-self-test")
    print(f"OBS xattr seed={xattr_source} restored={xattr}")
    print(f"OBS sparse logical_bytes={SPARSE_SIZE} seed_allocated_bytes={allocation_source} "
          f"restored_allocated_bytes={allocated}")
    print("OBS not-promised=uid,gid,atime,ctime,symlink-metadata,acl,xattr,sparse-allocation,extra-entries")


def main(argv):
    if argv in (["-h"], ["--help"]):
        print("Usage: python3 rootfs.py {seed|verify} <fixture-dir>")
        print(__doc__.strip())
        return 0
    if len(argv) != 2 or argv[0] not in ("seed", "verify") or not argv[1]:
        print("RESULT ERROR usage: python3 rootfs.py {seed|verify} <fixture-dir>")
        return 0
    action, path = argv
    if action == "seed":
        old_umask = os.umask(0o077)
        try:
            with fixture_directory(path, create=True) as base:
                seed(base)
        except (OSError, ValueError, WrongKind) as exc:
            print(f"RESULT ERROR seed: {str(exc)!r}")
        else:
            print("RESULT SEEDED")
        finally:
            os.umask(old_umask)
        return 0

    mismatches = inconclusive_checks = 0

    def mismatch(entry, detail):
        nonlocal mismatches
        mismatches += 1
        print(f"MISMATCH {entry!a} {detail}")

    def inconclusive(entry, detail):
        nonlocal inconclusive_checks
        inconclusive_checks += 1
        print(f"INCONCLUSIVE {entry!a} {detail}")

    try:
        with fixture_directory(path) as base:
            verify(base, mismatch, inconclusive)
    except OSError as exc:
        report_access("fixture-dir", exc, mismatch, inconclusive)
    except ValueError as exc:
        inconclusive("fixture-dir", repr(str(exc)))
    if mismatches:
        print(f"RESULT MISMATCH count={mismatches} inconclusive={inconclusive_checks}")
        return 1
    if inconclusive_checks:
        print(f"RESULT INCONCLUSIVE count={inconclusive_checks}")
    else:
        print("RESULT VERIFIED")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
