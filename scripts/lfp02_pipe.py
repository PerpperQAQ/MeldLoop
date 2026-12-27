"""Bounded diagnostics for the local native integration fixture's subprocesses."""
import hashlib
import json
import os
import queue
import time


class PipeReader:
    def __init__(self, stream, label, private_path, secrets=()):
        self.stream, self.label, self.private_path = stream, label, private_path
        self.secrets = secrets
        self.queue = queue.Queue()
        self.non_json_lines = self.non_json_bytes = 0
        self.prefix = bytearray()
        self.eof = False

    def run(self):
        try:
            for line in self.stream:
                try:
                    value = json.loads(line)
                    if not isinstance(value, dict):
                        raise ValueError('non-object protocol value')
                    self.queue.put(value)
                except ValueError:
                    for secret in self.secrets:
                        line = line.replace(secret, '[REDACTED]')
                    data = line.encode()
                    self.non_json_lines += 1
                    self.non_json_bytes += len(data)
                    self.prefix.extend(data[:max(0, 4096-len(self.prefix))])
        finally:
            # Private, bounded, and redacted. Public receipts carry only metadata.
            fd = os.fdopen(os.open(self.private_path, os.O_CREAT | os.O_WRONLY | os.O_TRUNC, 0o600), 'wb')
            with fd:
                fd.write(self.prefix)
            self.eof = True
            self.queue.put({'_pipe_eof': self.label})

    def read(self, seconds=30):
        if self.eof and self.queue.empty():
            raise EOFError(self.label+' stdout closed before expected response')
        deadline = time.monotonic()+seconds
        try:
            value = self.queue.get(timeout=max(0, deadline-time.monotonic()))
        except queue.Empty as e:
            raise TimeoutError(self.label+' protocol wait exceeded '+str(seconds)+' seconds') from e
        if '_pipe_eof' in value:
            raise EOFError(self.label+' stdout closed before expected response')
        return value

    def receipt(self):
        return {'stream': self.label, 'eof': self.eof,
                'non_json_lines': self.non_json_lines, 'non_json_bytes': self.non_json_bytes,
                'private_prefix_bytes': len(self.prefix),
                'private_prefix_sha256': hashlib.sha256(self.prefix).hexdigest()}
