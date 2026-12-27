import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from uuid import uuid4

from lfp10_backup_status import backup_attempt, utcnow
from lfp10_live_capture import ChangedDuringCapture, stage_live_snapshot


class LiveCaptureTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.base = Path(temp.name)
        self.source = self.base / 'source'
        self.code = self.source / 'repo' / 'work' / 'code'
        self.code.parent.mkdir(parents=True)
        self.code.write_text('A')
        self.code.chmod(0o750)
        self.out = self.base / 'snapshot'
        self.root = ['repo/work']

    def capture(self, sql, attempts=3):
        return stage_live_snapshot(self.source, self.root, self.out,
                                   [sys.executable, '-c', sql, str(self.code)], attempts)

    def test_retry_discards_first_file_and_sql_pair(self):
        sql = """from pathlib import Path
import sys
p = Path(sys.argv[1]); print(p.read_text())
if p.read_text() == 'A': p.write_text('B')
"""
        result = self.capture(sql)
        self.assertEqual(result['attempts'], 2)
        self.assertEqual(result['files'], 1)
        code = self.out / self.code.relative_to(self.source)
        self.assertEqual(code.read_bytes(), b'B')
        self.assertEqual(code.stat().st_mode & 0o777, 0o750)
        self.assertEqual((self.out / 'database.sql').read_bytes(), b'B\n')

    def test_continuous_in_place_writer_keeps_last_verified(self):
        project = str(uuid4())
        status = self.base / 'status'
        with backup_attempt(status, project) as confirm:
            captured = utcnow()
            self.capture("print('stable')")
            previous = confirm(captured, scope='live_read_only', snapshot_id=str(uuid4()))
        old = self.out
        self.out = self.base / 'next'
        # Same inode, size and restored mtime in each export. ctime still detects the write.
        sql = """import os, sys
from pathlib import Path
p = Path(sys.argv[1]); st = p.stat()
p.write_text('B' if p.read_text() == 'A' else 'A')
os.utime(p, ns=(st.st_atime_ns, st.st_mtime_ns)); print('sql')
"""
        with self.assertRaises(ChangedDuringCapture), backup_attempt(status, project):
            self.capture(sql)
        self.assertFalse(self.out.exists())
        self.assertEqual((old / self.code.relative_to(self.source)).read_text(), 'A')
        record = json.loads((status / (project + '.json')).read_bytes())
        self.assertEqual(record['phase'], 'failed')
        self.assertEqual(record['last_verified'], previous)

    def test_refuses_unsafe_entries_and_incomplete_export(self):
        for roots in [[], ['..'], ['.'], ['/'], ['database.sql'], ['repo', 'repo/work']]:
            with self.subTest(roots=roots), self.assertRaises(ValueError):
                self.root = roots
                self.capture("print('sql')")
        self.root = ['repo/work']
        with self.assertRaisesRegex(ValueError, 'Empty'):
            self.capture('pass')
        with self.assertRaises(subprocess.CalledProcessError):
            self.capture('raise SystemExit(5)')
        with self.assertRaises(FileNotFoundError):
            stage_live_snapshot(self.source, self.root, self.out, [self.base / 'missing-dump'])
        extra = self.code.with_name('extra')
        extra.symlink_to(self.base)
        with self.assertRaisesRegex(ValueError, 'Unsupported'):
            self.capture("print('sql')")
        extra.unlink()
        os.mkfifo(extra)
        with self.assertRaisesRegex(ValueError, 'Unsupported'):
            self.capture("print('sql')")
        self.assertFalse(self.out.exists())
