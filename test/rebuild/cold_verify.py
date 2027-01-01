#!/usr/bin/env python3
"""Boot both restored synthetic database directories in a networkless lab container."""
import argparse
from pathlib import Path
import signal

from fixture import Runtime, private, snapshot


def verify(engine, rt, directory, log):
    sockets = rt.sockets
    if engine == "postgresql":
        pg = rt.pg / "bin"
        sock = sockets / ".s.PGSQL.55432"
        server = [rt.binary(pg / "postgres"), "-D", directory, "-h", "", "-p", "55432",
                  "-k", sockets, "-c", "unix_socket_permissions=0700", "-c", "shared_buffers=8MB",
                  "-c", "max_connections=10", "-c", "autovacuum=off", "-c", "jit=off"]
        client = [rt.binary(pg / "psql"), "-X", "-w", "-qAt", "-F", "\t", "-v", "ON_ERROR_STOP=1",
                  "-h", sockets, "-p", "55432", "-U", "fixture", "-d", "postgres"]
        check = b"SELECT current_setting('server_version_num')::int / 10000 = 16 AND current_setting('listen_addresses') = '';"
        response, stop = b"t", signal.SIGINT
    else:
        share = rt.share / "mysql"
        sock = sockets / "m.sock"
        server = [rt.binary(rt.usr / "sbin/mariadbd"), "--no-defaults", f"--basedir={rt.usr}",
                  f"--datadir={directory}", f"--lc-messages-dir={share}", f"--character-sets-dir={share}/charsets",
                  f"--plugin-dir={rt.usr}/lib/mysql/plugin", f"--tmpdir={sockets}", f"--pid-file={sockets}/m.pid",
                  f"--socket={sock}", "--skip-networking", "--skip-grant-tables", "--skip-name-resolve",
                  "--skip-log-bin", "--local-infile=0", "--character-set-server=utf8mb4", "--max-connections=10",
                  "--innodb-buffer-pool-size=16M", "--innodb-log-file-size=8M", "--aria-pagecache-buffer-size=4M",
                  "--key-buffer-size=2M"]
        client = [rt.binary(rt.usr / "bin/mariadb"), "--no-defaults", "--protocol=socket", f"--socket={sock}",
                  "--user=fixture", "--skip-reconnect", "--local-infile=0", "--default-character-set=utf8mb4",
                  "--batch", "--raw", "--skip-column-names", "--binary-mode", "fixture"]
        check = b"SELECT VERSION() LIKE '10.11.%MariaDB%' AND @@global.skip_networking = 1;"
        response, stop = b"1", signal.SIGTERM

    def query(sql, probe=False):
        return rt.command(client, log, sql, probe=probe, timeout=5 if probe else 60)

    def check_rows():
        if query(check).strip() != response:
            raise RuntimeError(f"{engine}: wrong server version or TCP enabled")
        snapshot(engine, query, "v2")

    rt.serve(server, sock, log, lambda: query(b"SELECT 1;", True).strip() == b"1", check_rows, stop)
    print(f"{engine}: physical cold restore started without init/import; v2 rows, rollback and shutdown verified")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--prefix", required=True, type=Path)
    parser.add_argument("--root", required=True, type=Path)
    args = parser.parse_args()
    root = args.root.resolve(strict=True)
    sockets = private(root, "sockets", fresh=True)
    rt = Runtime(args.prefix, root, sockets)
    for engine in ("postgresql", "mariadb"):
        with (root / f"{engine}.log").open("xb") as log:
            verify(engine, rt, root / engine, log)


if __name__ == "__main__":
    main()
