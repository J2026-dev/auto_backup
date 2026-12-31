#!/usr/bin/env python3
"""Local-only Linux disaster recovery fixture. See README.md for the backup boundary."""

import argparse
import fcntl
import hashlib
import http.client
import json
import os
import socketserver
import sqlite3
import stat
import sys
import threading
from contextlib import closing, contextmanager
from http.server import BaseHTTPRequestHandler
from pathlib import Path
from urllib.parse import quote


MARKER = '.linux-dr-fixture-v1'
DB = 'db/store.sqlite3'
CATALOG = '客户 甲/春季 目录.csv'
UPLOAD = 'uploads/' + CATALOG
DOWNLOAD = '/downloads/' + quote(CATALOG)
PAID = {'v1': 2590, 'v2': 11390}
LARGE = 'uploads/归档 2025.bin'
EPOCH = 1735689600
ORDERS = {
    'v1': [(101, '杭州', 'paid', 2590), (102, '成都', 'pending', 8800),
           (103, '北京', 'cancelled', 3500)],
    'v2': [(101, '杭州', 'paid', 2590), (102, '成都', 'paid', 8800),
           (104, '西安', 'pending', 1299)],
}


def require(condition, message):
    if not condition:
        raise ValueError(message)


def directory(path):
    """Check every component without resolving through a symlink."""
    require(path.anchor == '/' and '..' not in path.parts, f'需要无 .. 的绝对路径: {path}')
    for part in (*reversed(path.parents), path):
        require(stat.S_ISDIR(part.lstat().st_mode), f'不是实际目录或存在符号链接: {part}')
    return path


def check_parent(work):
    require(work.name and '..' not in work.parts, '不能使用根目录或 ..')
    parent = directory(work.parent).lstat()
    require(not parent.st_mode & 0o022 or parent.st_mode & stat.S_ISVTX,
            f'共享可写的父目录必须有 sticky bit: {work.parent}')


def identity(path):
    info = directory(path).lstat()
    require(info.st_uid == os.geteuid() and not info.st_mode & 0o022,
            f'工作目录必须归当前用户所有且组/其他用户不可写: {path}')
    return [info.st_dev, info.st_ino]


def write_json(path, value):
    with path.open('x', encoding='utf-8') as out:
        json.dump(value, out, ensure_ascii=False, indent=2, sort_keys=True)
        out.write('\n')


def read_json(path):
    info = path.lstat()
    require(stat.S_ISREG(info.st_mode) and info.st_nlink == 1 and
            info.st_uid == os.geteuid() and not info.st_mode & 0o022,
            f'工作标记或清单不安全: {path}')
    with path.open(encoding='utf-8') as src:
        value = json.load(src)
    require(isinstance(value, dict), f'无效 JSON 对象: {path}')
    return value


def init(work):
    check_parent(work)
    work.mkdir(mode=0o700)  # Never adopt an existing directory, even an empty one.
    (work / 'manifests').mkdir()
    (work / 'source').mkdir()
    write_json(work / MARKER, {key: identity(work / key) for key in ('.', 'manifests', 'source')})
    print(f'已创建独立工作目录: {work}')


@contextmanager
def checked_work(work, writing):
    check_parent(work)
    directory(work)
    fd = os.open(work, os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        fcntl.flock(fd, (fcntl.LOCK_EX if writing else fcntl.LOCK_SH) | fcntl.LOCK_NB)
        marker = read_json(work / MARKER)
        # Verification still works when the original source has been lost.
        keys = ('.', 'manifests', 'source') if writing else ('.', 'manifests')
        for key in keys:
            require(marker.get(key) == identity(work / key), f'工作标记不匹配: {work / key}')
        yield
    finally:
        os.close(fd)


def make_database(path, version):
    # Snapshot an open application connection; never copy a live database file.
    with closing(sqlite3.connect(':memory:')) as db:
        db.execute('CREATE TABLE orders(id INTEGER PRIMARY KEY, city TEXT NOT NULL, '
                   'status TEXT NOT NULL, cents INTEGER NOT NULL CHECK(cents > 0))')
        db.executemany('INSERT INTO orders VALUES(?,?,?,?)', ORDERS['v1'])
        if version == 'v2':
            db.execute("UPDATE orders SET status='paid' WHERE id=102")
            db.execute('DELETE FROM orders WHERE id=103')
            db.execute("INSERT INTO orders VALUES(104,'西安','pending',1299)")
        db.commit()
        path.touch(exist_ok=False)
        with closing(sqlite3.connect(path)) as snapshot:
            db.backup(snapshot)
    path.chmod(0o640)


@contextmanager
def readonly_database(path):
    with closing(sqlite3.connect(path.as_uri() + '?mode=ro&immutable=1', uri=True)) as db:
        db.execute('PRAGMA trusted_schema=OFF')
        yield db


def check_database(path, version):
    with readonly_database(path) as db:
        require(db.execute('PRAGMA integrity_check').fetchall() == [('ok',)], 'integrity_check 失败')
        rows = db.execute('SELECT id,city,status,cents FROM orders ORDER BY id').fetchall()
        require(rows == ORDERS[version], f'订单明细与 {version} 不符')
        paid = db.execute("SELECT sum(cents) FROM orders WHERE status='paid'").fetchone()[0]
        require(paid == PAID[version], '实付总额不符')
        return paid


def put(root, name, content, mode=0o644):
    path = root / name
    with path.open('xb') as out:
        out.write(content.encode('utf-8') if isinstance(content, str) else content)
    path.chmod(mode)


def populate(work, version):
    root = work / 'source'
    first = version == 'v1'
    stamp = EPOCH if first else EPOCH + 86400
    changed = ['site/index.html', 'config/store.json', 'logs/access.log', DB, UPLOAD]
    if first:
        require(not any(root.iterdir()), '初始 source 必须为空')
        root.chmod(0o750)
        for name, mode in [('site', 0o755), ('site/assets', 0o755), ('config', 0o700),
                           ('uploads', 0o750), ('uploads/客户 甲', 0o750), ('logs', 0o750),
                           ('db', 0o700), ('cache', 0o750), ('cache/空 目录', 0o700), ('bin', 0o750)]:
            (root / name).mkdir()
            (root / name).chmod(mode)
        put(root, 'bin/health', '#!/bin/sh\nprintf "ok\\n"\n', 0o750)
        put(root, 'site/assets/store.css', 'body { color: #173c35; }\n')
        put(root, 'site/.well-known.txt', 'dr-fixture\n')
        put(root, 'logs/worker.log', '', 0o600)
        put(root, 'uploads/旧 报价.txt', '此报价仅在 v1 有效\n', 0o640)
        put(root, 'uploads/草稿.txt', '同一份说明，第二版改名\n')
        put(root, LARGE, hashlib.shake_256(b'dr-archive-v1').digest(6 * 1024 * 1024), 0o640)
        os.link(root / 'site/assets/store.css', root / 'site/assets/theme.css')
        (root / 'site/downloads').symlink_to('../uploads')
        (root / 'logs/current').symlink_to('access.log')
    else:
        # Only move fixed names from the verified v1. No deletion, glob, or recursive cleanup.
        for name in changed:
            directory((root / name).parent)
        history = work / 'retired-v1'
        history.mkdir()
        for name in [*changed, 'uploads/旧 报价.txt']:
            (root / name).rename(history / Path(name).name)
        (root / 'uploads/草稿.txt').rename(root / 'uploads/发布 说明.txt')
        put(root, 'uploads/新 商品.txt', '新品：绿茶\n', 0o640)
        changed.append('uploads/新 商品.txt')

    put(root, 'site/index.html', '<!doctype html><meta charset="utf-8">'
        '<link rel="stylesheet" href="/assets/store.css">'
        f'<h1>山茶商店 {version}</h1><a href="{DOWNLOAD}">目录</a>\n')
    put(root, 'config/store.json', json.dumps({'release': version, 'currency': 'CNY',
        'page_size': 20 if first else 40}, indent=2) + '\n', 0o600 if first else 0o640)
    put(root, UPLOAD, '商品,分\n绿茶,2590\n' + ('' if first else '茶杯,1299\n'), 0o640)
    put(root, 'logs/access.log', '2025-01-01 GET / 200\n' +
        ('' if first else '2025-01-02 POST /orders/104 201\n'), 0o640)
    make_database(root / DB, version)
    # Use whole seconds, including directories and symlinks, after all children are in place.
    paths = list(root.rglob('*')) if first else [root / name for name in changed]
    for path in set(paths) | {p.parent for p in paths} | {root}:
        os.utime(path, (stamp, stamp), follow_symlinks=False)


def sha256(path):
    digest = hashlib.sha256()
    with path.open('rb') as src:
        for block in iter(lambda: src.read(256 * 1024), b''):
            digest.update(block)
    return digest.hexdigest()


def inventory(root, expected=None):
    entries, inodes = {}, {}

    def visit(path):
        name = str(path.relative_to(root))
        info = path.lstat()
        mode = info.st_mode
        kind = {stat.S_IFREG: 'file', stat.S_IFDIR: 'dir', stat.S_IFLNK: 'symlink'}.get(
            stat.S_IFMT(mode), 'special')
        item = entries[name] = dict(kind=kind, mode=f'{stat.S_IMODE(mode):04o}',
                                    uid=info.st_uid, gid=info.st_gid, mtime_ns=info.st_mtime_ns)
        # Never open an unexpected file, follow a link or walk an unrelated subtree.
        if expected is not None and expected.get(name, {}).get('kind') != kind:
            return
        if kind == 'dir':
            for child in sorted(path.iterdir()):
                visit(child)
        elif kind == 'symlink':
            item['target'] = os.readlink(path)
        elif kind == 'file':
            item.update(size=info.st_size, nlink=info.st_nlink, sha256=sha256(path))
            if info.st_nlink > 1:
                item['hardlink_group'] = inodes.setdefault((info.st_dev, info.st_ino), name)
        else:
            raise ValueError(f'不支持特殊文件: {path}')

    visit(root)
    return entries


def verify(work, version, root):
    manifest = read_json(work / 'manifests' / f'{version}.json')
    expected = manifest.get('entries')
    require(manifest.get('version') == version and isinstance(expected, dict) and
            {'.', DB, LARGE, UPLOAD, 'site/index.html', 'site/assets/store.css'} <= expected.keys()
            and all(isinstance(item, dict) for item in expected.values()), '清单缺损或版本不符')
    actual = inventory(root, expected)
    errors = []
    for name in sorted(expected.keys() | actual.keys()):
        if name not in actual:
            errors.append(f'缺失 {name!r}')
        elif name not in expected:
            errors.append(f'额外 {name!r}')
        else:
            old, new = expected[name], actual[name]
            for field in sorted(old.keys() | new.keys()):
                if old.get(field) != new.get(field):
                    errors.append(f'{name!r} {field}: 期望 {old.get(field)!r}, 实际 {new.get(field)!r}')
    paid = None
    if actual.get(DB, {}).get('kind') == 'file':
        try:
            paid = check_database(root / DB, version)
        except (sqlite3.Error, ValueError) as exc:
            errors.append(f'SQLite: {exc}')
    else:
        errors.append('SQLite: 缺少常规数据库文件')
    require(not errors, '\n'.join(errors))
    print(f'校验通过 {version}: {len(actual)} 项，SQLite 完整，实付 {paid} 分')
    return expected


def generate(work, version):
    root = work / 'source'
    manifests = work / 'manifests'
    present = {p.name for p in manifests.iterdir()}
    require(present in (set(), {'v1.json'}, {'v1.json', 'v2.json'}), '清单目录状态异常')
    if present:
        current = 'v2' if 'v2.json' in present else 'v1'
        require(current == 'v1' or version == current, '不允许回退，请用新工作目录重跑')
        verify(work, current, root)
        if current == version:
            return
    else:
        require(version == 'v1', '请先生成 v1')
    populate(work, version)
    check_database(root / DB, version)
    entries = inventory(root)
    write_json(manifests / f'{version}.json', {'version': version, 'entries': entries})
    print(f'{version} 已就绪。仅备份: {root}')


def summary(root):
    with (root / 'config/store.json').open(encoding='utf-8') as src:
        config = json.load(src)
    with readonly_database(root / DB) as db:
        paid = db.execute("SELECT sum(cents) FROM orders WHERE status='paid'").fetchone()[0]
    return json.dumps({'release': config['release'], 'currency': config['currency'],
                       'paid_cents': paid}).encode()


def http_probe(root, version, expected):
    # Only the known internal download link is used, and only after full verification.
    download = 'site/downloads/' + CATALOG
    require((root / download).resolve(strict=True) == root / UPLOAD, '下载链接越界')
    routes = {
        '/': ('site/index.html', 'text/html'),
        '/assets/store.css': ('site/assets/store.css', 'text/css'),
        DOWNLOAD: (download, 'text/csv'),
        '/api/summary': (None, 'application/json'),
    }

    class Handler(BaseHTTPRequestHandler):
        timeout = 3

        def log_message(self, *args):
            pass

        def do_GET(self):
            if self.path not in routes:
                self.send_error(404)
                return
            name, mime = routes[self.path]
            body = summary(root) if name is None else (root / name).read_bytes()
            self.send_response(200)
            self.send_header('Content-Type', mime + '; charset=utf-8')
            self.send_header('Content-Length', str(len(body)))
            self.end_headers()
            self.wfile.write(body)

    # TCPServer avoids hostname lookups. HTTPConnection bypasses proxy settings.
    with socketserver.TCPServer(('127.0.0.1', 0), Handler) as server:
        thread = threading.Thread(target=server.serve_forever, args=(0.05,), daemon=True)
        thread.start()
        try:
            for url, (name, mime) in routes.items():
                with closing(http.client.HTTPConnection(*server.server_address, timeout=4)) as conn:
                    conn.request('GET', url)
                    response = conn.getresponse()
                    body = response.read()
                    require(response.status == 200 and response.headers.get_content_type() == mime,
                            f'HTTP 状态或类型错误: {url}')
                    if name is None:
                        require(json.loads(body) == {'release': version, 'currency': 'CNY',
                                                     'paid_cents': PAID[version]}, 'HTTP 订单汇总错误')
                        continue
                    entry = expected[UPLOAD if url == DOWNLOAD else name]
                    require(hashlib.sha256(body).hexdigest() == entry['sha256'], f'HTTP 内容错误: {url}')
                    if url == '/':
                        html = body.decode()
                        require(f'山茶商店 {version}' in html and f'href="{DOWNLOAD}"' in html
                                and 'href="/assets/store.css"' in html, '首页版本或资源引用错误')
        finally:
            server.shutdown()
            thread.join()
    print('HTTP 通过: 首页、CSS、中文下载链接、订单汇总 (127.0.0.1，已关闭)')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest='command', required=True)
    for command in ('init', 'v1', 'v2'):
        commands.add_parser(command).add_argument('work', type=Path)
    sub = commands.add_parser('verify')
    sub.add_argument('work', type=Path)
    sub.add_argument('version', choices=('v1', 'v2'))
    sub.add_argument('restored', type=Path)
    sub.add_argument('--http', action='store_true', help='在 127.0.0.1 上临时验证站点')
    args = parser.parse_args()
    os.umask(0o077)
    work = args.work
    if args.command == 'init':
        init(work)
        return
    with checked_work(work, args.command != 'verify'):
        if args.command != 'verify':
            generate(work, args.command)
            return
        root = directory(args.restored)
        require(root != work and root not in work.parents and
                not any(work / name in (root, *root.parents)
                        for name in ('source', 'manifests', 'retired-v1')),
                '请指定独立的恢复目录，不能使用源树、工作根或清单目录')
        expected = verify(work, args.version, root)
        if args.http:
            http_probe(root, args.version, expected)


if __name__ == '__main__':
    try:
        main()
    except (OSError, ValueError, sqlite3.Error, http.client.HTTPException) as error:
        sys.exit(f'失败: {error}')
