import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch
from uuid import uuid4

from cryptography.hazmat.primitives.ciphers.aead import AESGCM
from lfp10_onedrive_backup import backup_once
from lfp10_restore import restore_checkpoint


class PortableRecoveryTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.directory = Path(temp.name)
        self.project = str(uuid4())
        self.snapshot = str(uuid4())
        self.archives = self.directory / "archives"
        self.keys = self.directory / "escrow"
        self.archives.mkdir()
        self.keys.mkdir(mode=0o700)
        stem = f"{self.project}-{self.snapshot}"
        self.key_path = self.keys / (stem + ".key")
        key = AESGCM.generate_key(bit_length=256)
        self.key_path.write_text(key.hex())
        self.key_path.chmod(0o600)
        nonce = os.urandom(12)
        self.cipher = nonce + AESGCM(key).encrypt(nonce, b"settled booking fixture", None)
        self.archive = self.archives / (stem + ".enc")
        self.archive.write_bytes(self.cipher)
        self.receipt = self.keys / (stem + ".receipt.json")
        self.record = dict(version=1, project=self.project, scope="settled_tasks",
                           snapshot_id=self.snapshot, sha256=hashlib.sha256(self.cipher).hexdigest())
        self.receipt.write_text(json.dumps(self.record))
        self.adapter = self.directory / "adapter"

    def restore(self):
        return restore_checkpoint(self.project, self.receipt, self.archives, self.keys, self.adapter)

    def test_only_pass_verified_bytes_to_adapter(self):
        def verify(args, **kwargs):
            self.assertEqual(args[:2], [self.adapter, self.project])
            self.assertEqual(args[2].read_bytes(), self.cipher)
            self.assertNotEqual(args[2], self.archive)
            self.assertEqual(args[3], self.key_path)

        with patch("subprocess.run", side_effect=verify) as adapter:
            self.assertEqual(self.restore()["sha256"], self.record["sha256"])
            adapter.assert_called_once()

    def test_live_validation_requires_fresh_project_scope_and_archive_hash(self):
        self.record["scope"] = "live_read_only"
        self.receipt.write_text(json.dumps(self.record))
        proof = {k: self.record[k] for k in ("scope", "project", "sha256")}
        paths = set()

        def verify(args, *, env, **kwargs):
            self.assertEqual(env["MELDLOOP_BACKUP_SCOPE"], "live_read_only")
            path = Path(env["MELDLOOP_BACKUP_VALIDATION_FILE"])
            self.assertFalse(path.exists())
            self.assertNotIn(path, paths)
            paths.add(path)
            if response is not None:
                path.write_text(response)

        with patch("subprocess.run", side_effect=verify):
            for response in (None, "broken", json.dumps(dict(proof, scope="settled_tasks")),
                             json.dumps(dict(proof, project=str(uuid4()))),
                             json.dumps(dict(proof, sha256="0" * 64))):
                with self.subTest(response=response), self.assertRaises(ValueError):
                    self.restore()
            response = json.dumps(proof)
            self.assertEqual(self.restore()["sha256"], proof["sha256"])

    def test_settled_adapter_cannot_publish_live_receipt(self):
        status = self.directory / "status"
        with patch("lfp10_onedrive_backup.publish_and_recall", return_value=self.record["sha256"]), \
                patch("subprocess.run"):
            with self.assertRaisesRegex(ValueError, "Missing live recovery"):
                backup_once(self.project, self.archives, self.keys, status, self.adapter, self.adapter,
                            scope="live_read_only")
            record = json.loads((status / (self.project + ".json")).read_bytes())
            self.assertEqual(record["phase"], "failed")
            self.assertNotIn("last_verified", record)
            self.assertEqual(list(self.keys.glob("*.receipt.json")), [self.receipt])

    def test_reject_unusable_receipts_before_restore(self):
        cases = [dict(phase="verified"), dict(self.record, project=str(uuid4())),
                 dict(self.record, snapshot_id=""), dict(self.record, scope="unknown"),
                 dict(self.record, sha256=""), dict(self.record, version=True)]
        for receipt in cases:
            with self.subTest(receipt=receipt), patch("subprocess.run") as adapter:
                self.receipt.write_text(json.dumps(receipt))
                with self.assertRaises(ValueError):
                    self.restore()
                adapter.assert_not_called()

    def test_reject_changed_archive_and_wrong_key(self):
        with patch("subprocess.run") as adapter:
            self.archive.write_bytes(self.cipher + b"changed")
            with self.assertRaisesRegex(ValueError, "checksum"):
                self.restore()
            self.archive.write_bytes(self.cipher)
            self.key_path.write_text(AESGCM.generate_key(bit_length=256).hex())
            with self.assertRaisesRegex(ValueError, "authentication"):
                self.restore()
            adapter.assert_not_called()

    def test_adapter_error_propagates(self):
        with patch("subprocess.run", side_effect=subprocess.CalledProcessError(7, "adapter")):
            with self.assertRaises(subprocess.CalledProcessError):
                self.restore()

    def test_receipt_publish_failure_keeps_previous_verified_point(self):
        status = self.directory / "status"
        with patch("lfp10_onedrive_backup.publish_and_recall", return_value=self.record["sha256"]), \
                patch("subprocess.run"):
            backup_once(self.project, self.archives, self.keys, status, self.adapter, self.adapter)
            path = status / (self.project + ".json")
            previous = json.loads(path.read_bytes())["last_verified"]
            stored = self.keys / (self.project + "-" + previous["snapshot_id"] + ".receipt.json")
            self.assertEqual(json.loads(stored.read_bytes()),
                             dict(previous, project=self.project, version=1, sha256=self.record["sha256"]))
            with patch("lfp10_onedrive_backup.save", side_effect=OSError("escrow unavailable")):
                with self.assertRaises(OSError):
                    backup_once(self.project, self.archives, self.keys, status, self.adapter, self.adapter)
            failed = json.loads(path.read_bytes())
            self.assertEqual(failed["phase"], "failed")
            self.assertEqual(failed["last_verified"], previous)
