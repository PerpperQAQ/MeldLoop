from datetime import timedelta
import json
import os
from pathlib import Path
import secrets
import tempfile
import unittest
from unittest.mock import patch
from uuid import uuid4
from cryptography.hazmat.primitives.ciphers.aead import AESGCM

from lfp10_backup_status import backup_attempt, scheduled_attempts, utcnow
from lfp10_onedrive_backup import verify_ciphertext


class BackupTest(unittest.TestCase):
    def test_failed_attempt_preserves_previous_verified_point(self):
        with tempfile.TemporaryDirectory() as tmp:
            project = str(uuid4())
            path = Path(tmp) / (project + ".json")
            with backup_attempt(tmp, project) as confirm:
                with self.assertRaises(BlockingIOError):
                    with backup_attempt(tmp, project):
                        self.fail("Concurrent backup acquired the writer lock")
                confirm(utcnow())
            old = json.loads(path.read_bytes())["last_verified"]
            with self.assertRaises(RuntimeError):
                with backup_attempt(tmp, project):
                    pass
            failed = json.loads(path.read_bytes())
            self.assertEqual(failed["phase"], "failed")
            self.assertEqual(failed["last_verified"], old)

    def test_observation_counts_unrecoverable_first_failure_and_silent_gap(self):
        from lfp10_backup_observation import observe
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp)
            project = str(uuid4())
            origin = utcnow()
            def at(seconds):
                return origin + timedelta(seconds=seconds)
            self.assertIsNone(observe(directory, project)['longest_verified_data_age_seconds'])
            for offset, success in [(0, False), (30, True), (60, False), (130, True)]:
                with patch('lfp10_backup_status.utcnow', side_effect=[at(offset), at(offset+2), at(offset+3)]):
                    if success:
                        with backup_attempt(directory, project) as confirm:
                            confirm(at(offset+1))
                    else:
                        with self.assertRaises(RuntimeError), backup_attempt(directory, project):
                            raise RuntimeError('fixture')
            result = observe(directory, project, now=at(150), interval=30)
            self.assertEqual(result['attempts'], dict(verified=2, failed=2, running=0))
            self.assertEqual(result['gaps_at_least_two_intervals'][0]['seconds'], 70)
            self.assertEqual(result['longest_verified_data_age_seconds'], 102)
            self.assertEqual(result['last_verified_age_seconds'], 19)

    def test_long_capture_starts_one_immediate_catchup(self):
        with patch("time.monotonic", side_effect=[0, 0, 200, 200, 205, 205]), patch("time.sleep") as sleep:
            self.assertEqual(list(scheduled_attempts(60, 3)), [1, 2, 3])
            self.assertEqual([call.args[0] for call in sleep.call_args_list], [0, 0, 55])

    def test_authenticate_before_publishing(self):
        with tempfile.TemporaryDirectory() as tmp:
            key = secrets.token_bytes(32)
            key_path = Path(tmp)/"sample.key"
            key_path.write_text(key.hex())
            os.chmod(key_path,0o600)
            nonce = secrets.token_bytes(12)
            path = Path(tmp)/"snapshot"
            original = nonce + AESGCM(key).encrypt(nonce,b"booking sample",None)
            path.write_bytes(original)
            verify_ciphertext(path,key_path)
            path.write_bytes(original[:-1] + bytes([original[-1] ^ 1]))
            with self.assertRaises(ValueError):
                verify_ciphertext(path,key_path)


if __name__ == "__main__":
    unittest.main()
