"""Read the project projection without holding the desktop service lock during cloud work."""
import fcntl
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import time
from unittest.mock import patch
from lfp10_desktop_rows import read_rows

def live_socket(data):
    rows=subprocess.check_output(['/bin/ps','-axo','command='],text=True).splitlines()
    for row in rows:
        if '/mysqld --no-defaults ' in row and (' --datadir='+str(data)+' ') in row:
            found=re.search(r' --socket=(/[^ ]+/db\.sock)(?: |$)',row)
            if found and Path(found[1]).is_socket():
                return Path(found[1])
    return None

def personal_rows(project, mapping):
    state=Path(mapping['desktop_state']).resolve(strict=True)
    mysql=Path(os.environ['MELDLOOP_MYSQL_BIN'])
    private=json.loads((state/'settings.json').read_bytes())['db']
    if not re.fullmatch(r'[a-f0-9]{48}',private):
        raise ValueError('Unsupported desktop database settings')
    with tempfile.TemporaryDirectory(dir=state.parent,prefix='.backup-cut-') as tmp, tempfile.TemporaryDirectory(dir='/private/tmp',prefix='meld-bk-') as ipc:
        temp=Path(tmp); data=state/'data'; proc=None
        with (state/'server.lock').open('r') as lock:
            try:
                fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
            except BlockingIOError:
                sock=live_socket(data)
                if not sock:raise RuntimeError('Desktop is starting or stopping; try the next capture')
            else:
                # Clone only under the same-volume private parent while the live DB is stopped.
                subprocess.run(['/bin/cp','-cR',data,temp/'data'],check=True,timeout=25)
                data=temp/'data';sock=Path(ipc)/'db.sock'
        try:
            if data.parent==temp:
                args=[mysql.with_name('mysqld'),'--no-defaults','--basedir='+str(mysql.parents[1]),'--datadir='+str(data),
                      '--skip-networking','--mysqlx=OFF','--skip-log-bin','--event-scheduler=OFF','--super-read-only',
                      '--socket='+str(sock),'--pid-file='+str(Path(ipc)/'pid')]
                proc=subprocess.Popen(args,stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
            config=temp/'read.cnf'
            config.write_text('[client]\nuser=workspace\npassword='+private+'\nsocket="'+str(sock)+'"\nprotocol=socket\n')
            config.chmod(0o600)
            for _ in range(120):
                if proc and proc.poll() is not None:raise RuntimeError('Isolated database clone failed to open')
                result=subprocess.run([mysql,'--defaults-file='+str(config),'-BN','-e','SELECT @@datadir'],capture_output=True,text=True)
                if result.returncode==0:
                    if Path(result.stdout.strip()).resolve()!=data.resolve():raise RuntimeError('Database path mismatch')
                    break
                time.sleep(.1)
            else:raise RuntimeError('Desktop database did not become readable')
            with patch.dict(os.environ,MELDLOOP_MYSQL_DEFAULTS=str(config)):
                return read_rows(project)
        finally:
            if proc:
                proc.terminate()
                proc.wait(timeout=35)
