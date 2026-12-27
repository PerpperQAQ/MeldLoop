#!/usr/bin/env python3
"""Test-only Docker observation: preserve argv, exit code, stdout and stderr.

Interactive lifelines exec Docker directly. No retry, fault injection or daemon
configuration change is performed. Only command names, timing and failures are
logged; inspect stdout (which can contain environment values) is never logged.
"""
import datetime
import json
import os
from pathlib import Path
import subprocess
import sys
import time

out = Path(sys.argv[1])
args = sys.argv[2:]
docker = '/usr/local/bin/docker'
if not args:
    raise SystemExit(2)
if args[0] in ('start', 'exec', 'attach'):
    os.execv(docker, [docker, *args])
started = datetime.datetime.now().astimezone().isoformat()
tick = time.monotonic()
result = subprocess.run([docker, *args], capture_output=True)
row = {'at': started, 'operation': args[0], 'elapsed_seconds': time.monotonic()-tick,
       'exit_code': result.returncode}
if result.returncode:
    row['stderr'] = result.stderr.decode(errors='replace')[:4096]
with out.open('a') as f:
    f.write(json.dumps(row) + '\n')
sys.stdout.buffer.write(result.stdout)
sys.stderr.buffer.write(result.stderr)
raise SystemExit(result.returncode)
