import io
from pathlib import Path
import tempfile
import time
import unittest
from lfp02_pipe import PipeReader

class PipeReaderTest(unittest.TestCase):
    def test_eof_non_json_is_bounded_and_redacted(self):
        with tempfile.TemporaryDirectory() as root:
            p=Path(root)/'private.log'
            r=PipeReader(io.StringIO('private-secret error\n' * 1000), 'controller',p,('private-secret',))
            r.run();begin=time.monotonic()
            with self.assertRaisesRegex(EOFError,'stdout closed'):
                r.read(30)
            self.assertLess(time.monotonic()-begin,.1)
            self.assertEqual(len(p.read_bytes()),4096)
            self.assertNotIn(b'private-secret',p.read_bytes())
            self.assertEqual(p.stat().st_mode & 0o777,0o600)
            self.assertEqual(r.receipt()['non_json_lines'],1000)

    def test_buffered_message_precedes_eof(self):
        with tempfile.TemporaryDirectory() as root:
            r=PipeReader(io.StringIO('FAIL details\n{"ready":true}\n'), 'model',Path(root)/'log')
            r.run();self.assertEqual(r.read(),{'ready':True})
            with self.assertRaises(EOFError):r.read()
            with self.assertRaises(EOFError):r.read()

    def test_wait_budget_is_not_reset(self):
        with tempfile.TemporaryDirectory() as root:
            r=PipeReader(io.StringIO(''), 'controller',Path(root)/'log')
            begin=time.monotonic()
            with self.assertRaisesRegex(TimeoutError,'controller protocol wait'):r.read(.02)
            self.assertLess(time.monotonic()-begin,.2)

if __name__=='__main__':unittest.main()
