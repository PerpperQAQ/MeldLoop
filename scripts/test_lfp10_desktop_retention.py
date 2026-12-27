from datetime import timedelta
import fcntl
import hashlib
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
from uuid import uuid4

from lfp10_backup_status import backup_id, DESKTOP_SCOPE, utcnow
from lfp10_desktop_retention import expire_desktop, PENDING, RECEIPT


class DesktopRetentionTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        self.keys, self.archives, self.status = [root / name for name in ('keys', 'archives', 'status')]
        self.keys.mkdir(mode=0o700)
        self.archives.mkdir()
        (self.status / 'desktop').mkdir(parents=True)
        self.project = 'retention-test'
        self.storage = backup_id(self.project)
        self.now = utcnow()
        self.old = self.point(31)
        self.latest = self.point(0)
        latest = json.loads((self.keys / (self.latest + RECEIPT)).read_bytes())
        self.path = self.status / 'desktop' / (self.storage + '.json')
        self.path.write_text(json.dumps(dict(project=self.storage, phase='verified', last_verified=latest)))
        self.lock = self.path.with_suffix('.lock')
        self.lock.touch()
        # Business restore with real encryption and the real adapter is exercised by the MySQL drill.
        patcher = patch('lfp10_desktop_retention.restore_checkpoint')
        self.restore = patcher.start()
        self.addCleanup(patcher.stop)

    def point(self, age):
        snap = str(uuid4())
        stem = self.storage + '-' + snap
        data = stem.encode()
        (self.keys / (stem + '.key')).write_bytes(b'test key')
        (self.archives / (stem + '.enc')).write_bytes(data)
        date = (self.now - timedelta(days=age)).isoformat()
        record = dict(version=2, project=self.project, backup_id=self.storage, scope=DESKTOP_SCOPE,
                      snapshot_id=snap, sha256=hashlib.sha256(data).hexdigest(), captured_at=date, verified_at=date)
        (self.keys / (stem + RECEIPT)).write_text(json.dumps(record))
        return stem

    def prune(self, apply=True):
        return expire_desktop(self.project, self.archives, self.keys, self.status, Path('/fixture/restore'),
                              apply=apply, now=self.now)

    def test_preflight_never_partially_prunes_a_damaged_batch(self):
        corrupt = self.point(32)
        (self.archives / (corrupt + '.enc')).write_bytes(b'damaged')
        self.assertRaisesRegex(ValueError, 'checksum mismatch', self.prune)
        self.assertTrue((self.keys / (self.old + RECEIPT)).exists())
        self.assertTrue((self.archives / (self.old + '.enc')).exists())
        self.assertEqual(list(self.keys.glob('*'+PENDING)), [])

    def test_retry_resumes_interrupted_deletion_and_protects_unknown_files(self):
        (self.keys / (self.old + RECEIPT)).rename(self.keys / (self.old + PENDING))
        (self.archives / (self.old + '.enc')).unlink()
        orphan = self.keys / (self.storage + '-' + str(uuid4()) + '.key')
        orphan.write_text('unreceipted')
        self.assertEqual(self.prune(False)['expire'], [self.old])
        self.restore.assert_not_called()
        self.assertTrue((self.keys / (self.old + PENDING)).exists())
        self.assertEqual(self.prune()['expire'], [self.old])
        self.assertFalse((self.keys / (self.old + PENDING)).exists())
        self.assertFalse((self.keys / (self.old + '.key')).exists())
        self.assertEqual(orphan.read_text(), 'unreceipted')
        self.assertEqual(self.prune()['expire'], [])

    def test_failed_restore_failed_backup_or_busy_writer_prevents_deletion(self):
        self.restore.side_effect = ValueError('broken latest')
        self.assertRaisesRegex(ValueError, 'broken latest', self.prune)
        with self.lock.open() as file:
            fcntl.flock(file, fcntl.LOCK_EX)
            self.assertRaises(BlockingIOError, self.prune)
        state = json.loads(self.path.read_bytes())
        self.path.write_text(json.dumps(dict(state, phase='failed')))
        self.assertRaisesRegex(ValueError, 'successful backup', self.prune)
        self.assertTrue((self.keys / (self.old + RECEIPT)).exists())

    def test_foreign_receipt_identity_stale_or_missing_latest_stops_cleanup(self):
        receipt = self.keys / (self.old + RECEIPT)
        raw = receipt.read_text()
        receipt.write_text(json.dumps(dict(json.loads(raw),project='other')))
        self.assertRaisesRegex(ValueError, 'project mismatch', self.prune)
        receipt.write_text(raw)
        self.now += timedelta(days=35)
        self.assertRaisesRegex(ValueError, 'stale', self.prune)
        (self.keys / (self.latest + RECEIPT)).unlink()
        self.assertRaisesRegex(ValueError, 'missing', self.prune)
        self.assertTrue(receipt.exists())
