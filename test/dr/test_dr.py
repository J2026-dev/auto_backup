"""Offline end-to-end tests. Everything lives in a new private directory under /tmp."""

import json
import os
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from contextlib import closing
from pathlib import Path


SCRIPT = Path(__file__).with_name('dr.py').absolute()


def restore(source, destination):
    """Simulate a metadata-preserving restore without linking back to the source."""
    copies = {}

    def copy_file(src, dst):
        info = os.stat(src)
        key = (info.st_dev, info.st_ino)
        if key in copies:
            os.link(copies[key], dst)
        else:
            shutil.copy2(src, dst)
            copies[key] = dst
        return dst

    shutil.copytree(source, destination, symlinks=True, copy_function=copy_file)


class DisasterRecovery(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix='linux-dr-', dir='/tmp')
        self.addCleanup(temp.cleanup)
        self.base = Path(temp.name)
        self.work = self.base / '业务 演练'
        self.source = self.work / 'source'
        self.dest = self.base / '恢复 #1?'
        self.cli('init', self.work)

    def cli(self, *args, fail=False):
        result = subprocess.run([sys.executable, '-I', '-B', SCRIPT, *args], cwd=self.base,
                                capture_output=True, encoding='utf-8', timeout=15)
        output = result.stderr + result.stdout
        self.assertEqual(result.returncode, 1 if fail else 0, output)
        self.assertNotIn('Traceback', output)
        return output

    def test_two_snapshots(self):
        self.cli('v2', self.work, fail=True)
        self.cli('v1', self.work)
        self.cli('v1', self.work)
        restore(self.source, self.dest)
        original = (self.work / 'manifests/v1.json').read_bytes()
        self.cli('v2', self.work)
        self.cli('v2', self.work)
        self.cli('v1', self.work, fail=True)
        second = self.work / '恢复 v2'
        restore(self.source, second)
        self.assertEqual(original, (self.work / 'manifests/v1.json').read_bytes())
        self.assertNotIn('manifests', os.listdir(second))
        self.assertTrue((self.dest / 'uploads/旧 报价.txt').is_file())
        self.assertFalse((second / 'uploads/旧 报价.txt').exists())
        self.assertTrue((second / 'uploads/新 商品.txt').is_file())
        self.assertFalse((second / 'uploads/草稿.txt').exists())
        self.assertEqual((self.dest / 'uploads/草稿.txt').read_bytes(),
                         (second / 'uploads/发布 说明.txt').read_bytes())
        self.assertEqual(list((second / 'cache/空 目录').iterdir()), [])
        for version in ('v1', 'v2'):
            entries = json.loads((self.work / f'manifests/{version}.json').read_text())['entries']
            size = sum(item.get('size', 0) for item in entries.values())
            self.assertTrue(5 * 1024**2 <= size <= 10 * 1024**2)
        self.source.rename(self.work / 'source-offline')
        for version, target, total in [('v1', self.dest, '2590'), ('v2', second, '11390')]:
            output = self.cli('verify', self.work, version, target, '--http')
            self.assertIn('HTTP 通过', output)
            self.assertIn('订单汇总', output)
            self.assertIn(total, output)
            self.assertEqual(os.listdir(target / 'db'), ['store.sqlite3'])
        self.cli('verify', self.work, 'v1', second, fail=True)

    def test_separate_reference_and_reproducibility(self):
        self.cli('v1', self.work)
        restore(self.source, self.dest)
        other = self.base / 'new-work'
        self.cli('init', other)
        saved = self.work / 'manifests/v1.json'
        reference = other / 'manifests/v1.json'
        shutil.copy2(saved, reference)
        self.cli('verify', other, 'v1', self.dest)
        self.assertEqual(list((other / 'source').iterdir()), [])
        another = self.base / 'repeat'
        self.cli('init', another)
        for version in ('v1', 'v2'):
            self.cli(version, self.work)
            self.cli(version, another)
            manifest = f'manifests/{version}.json'
            self.assertEqual((self.work / manifest).read_bytes(), (another / manifest).read_bytes())

    def test_detect_changes(self):
        self.cli('v1', self.work)
        restore(self.source, self.dest)
        archive = self.dest / 'uploads/归档 2025.bin'
        info = archive.stat()
        with archive.open('r+b') as out:
            out.seek(-1, 2)
            last = out.read()[0]
            out.seek(-1, 2)
            out.write(bytes([last ^ 1]))
        os.utime(archive, ns=(info.st_atime_ns, info.st_mtime_ns))
        (self.dest / 'bin/health').chmod(0o640)
        (self.dest / 'cache/空 目录').rmdir()
        (self.dest / 'logs/worker.log').rename(self.dest / 'logs/extra')
        css = self.dest / 'site/assets/store.css'
        copy = css.with_name('theme.css')
        copy.unlink()
        shutil.copy2(css, copy)
        link = self.dest / 'site/downloads'
        link.unlink()
        link.symlink_to(self.base)
        os.mkfifo(self.dest / 'unexpected-fifo')
        with closing(sqlite3.connect(self.dest / 'db/store.sqlite3')) as db:
            db.execute("UPDATE orders SET city='武汉' WHERE id=101")
            db.commit()
        output = self.cli('verify', self.work, 'v1', self.dest, '--http', fail=True)
        for problem in ('归档 2025.bin\' sha256', 'health\' mode', 'mtime_ns', '缺失', '空 目录',
                        '额外', 'logs/extra', 'unexpected-fifo', 'hardlink_group', 'target', '订单明细'):
            self.assertIn(problem, output)
        self.assertNotIn('HTTP 通过', output)
        (self.dest / 'db/store.sqlite3').write_bytes(b'not a database')
        self.assertIn('SQLite:', self.cli('verify', self.work, 'v1', self.dest, fail=True))

    def test_path_guards(self):
        self.cli('init', self.work, fail=True)
        self.cli('init', self.base / 'missing/child', fail=True)
        self.cli('init', 'relative', fail=True)
        self.cli('init', self.work / '../unsafe', fail=True)
        shared = self.base / 'shared'
        shared.mkdir()
        shared.chmod(0o777)
        self.cli('init', shared / 'work', fail=True)
        self.assertFalse((shared / 'work').exists())
        alias = self.base / 'alias'
        alias.symlink_to(self.work)
        self.cli('init', alias / 'nested', fail=True)
        self.cli('v1', alias, fail=True)
        self.cli('v1', self.base, fail=True)
        self.cli('v1', self.work)
        self.cli('verify', self.work, 'v1', self.source, fail=True)
        self.cli('verify', self.work, 'v1', alias / 'source', fail=True)
        self.cli('verify', self.work, 'v1', self.dest, fail=True)
        self.assertFalse(self.dest.exists())
        self.source.rename(self.work / 'old')
        self.source.mkdir()
        self.assertIn('工作标记', self.cli('v2', self.work, fail=True))
        marker = self.work / '.linux-dr-fixture-v1'
        marker.rename(self.work / 'old-marker')
        marker.symlink_to('old-marker')
        self.cli('v1', self.work, fail=True)
        self.assertEqual(list(self.source.iterdir()), [])

    def test_no_traversal_through_replaced_directory(self):
        self.cli('v1', self.work)
        target = self.base / 'outside'
        (self.source / 'db').rename(target)
        (self.source / 'db').symlink_to(target)
        before = (target / 'store.sqlite3').read_bytes()
        output = self.cli('v2', self.work, fail=True)
        self.assertIn("'db' kind", output)
        self.assertIn('缺失', output)
        self.assertEqual(before, (target / 'store.sqlite3').read_bytes())
        self.assertFalse((self.work / 'retired-v1').exists())

    def test_refuse_modified_source(self):
        self.cli('v1', self.work)
        before = (self.source / 'site/index.html').read_bytes()
        sentinel = self.source / '重要.txt'
        sentinel.write_bytes(b'untouched')
        self.cli('v2', self.work, fail=True)
        self.assertEqual(sentinel.read_bytes(), b'untouched')
        self.assertEqual(before, (self.source / 'site/index.html').read_bytes())
        self.assertFalse((self.work / 'retired-v1').exists())
        self.assertFalse((self.work / 'manifests/v2.json').exists())


if __name__ == '__main__':
    unittest.main(verbosity=2)
