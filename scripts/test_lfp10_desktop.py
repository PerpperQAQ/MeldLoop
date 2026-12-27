import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
from uuid import uuid4

from lfp10_backup_status import DESKTOP_SCOPE, backup_id
from lfp10_desktop_rows import QUERIES, validate
from lfp10_desktop_snapshot import safe_path
from lfp10_restore import restore_checkpoint


class DesktopRecoveryTest(unittest.TestCase):
    def test_storage_mapping_and_unsupported_receipts(self):
        project = 'booking-team'
        self.assertEqual(backup_id(project), 'f9e2aef4-d265-5d50-9f10-3e4363ffee4e')
        self.assertNotEqual(backup_id(project), backup_id('Booking-team'))
        for p in ('', '../team', '/other', 'a'*65):
            with self.subTest(p=p), self.assertRaises(ValueError):
                backup_id(p)
        receipt = dict(project=project, version=2, backup_id=backup_id(project), scope=DESKTOP_SCOPE,
                       snapshot_id=str(uuid4()), sha256='0'*64)
        with tempfile.TemporaryDirectory() as tmp, patch('lfp10_restore.verify_restore_adapter') as verifier:
            directory = Path(tmp)
            path = directory/'receipt.json'
            for change in [dict(project='other'), dict(version=1), dict(scope='live_read_only'), dict(backup_id=str(uuid4()))]:
                path.write_text(json.dumps(dict(receipt, **change)))
                with self.subTest(change=change), self.assertRaises(ValueError):
                    restore_checkpoint(project, path, directory, directory, directory/'adapter')
            verifier.assert_not_called()

    def test_broken_links_and_foreign_records_rejected(self):
        rows = {kind: [] for kind in QUERIES}
        rows.update(projects=[['target', 'name', 12, None]], users=[[12,'owner','']], issues=[['item','target',1,'title','todo',12,'desc',None,[],None]])
        validate('target', rows)
        for change in [dict(projects=[]), dict(users=[]), dict(members=[['other',12,'member']]),
                       dict(threads=[['id','other']]), dict(comments=[['id','missing','body',None,None]]),
                       dict(issues=[rows['issues'][0][:-1]+['foreign-thread']])]:
            with self.subTest(change=change), self.assertRaises(ValueError):
                validate('target', dict(rows, **change))

    def test_reject_archive_path_aliases(self):
        for name in ('/root', '../root', '.git/config', 'foo/.GiT/config', './config', 'a//b'):
            with self.subTest(name=name), self.assertRaises(ValueError):
                safe_path(name)

    def test_legacy_projection_still_restores_and_unreferenced_review_is_refused(self):
        from lfp10_desktop_snapshot import FORMAT, LEGACY_FORMAT, materialize
        rows = {kind: [] for kind in QUERIES}
        rows.update(projects=[['target', 'name', 12, None]], users=[[12, 'owner', '']])
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            materialize('target', dict(format=LEGACY_FORMAT, project='target', rows=rows, repositories={}), root)
            self.assertTrue((root/'coordination.sqlite').is_file())
            extra = dict(manifests={}, blobs={'0'*64: 'AA=='})
            with self.assertRaisesRegex(ValueError, 'Unreferenced'):
                materialize('target', dict(format=FORMAT, project='target', rows=rows,
                                           repositories={}, review_objects=extra), root)
