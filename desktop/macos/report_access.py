"""Grant or revoke the personal desktop's report reader by account ID and login."""
import argparse
import fcntl
import json
import os
from pathlib import Path
import tempfile
import sqlite3
import time
import uuid
from contextlib import closing


def update(state, action, user_id, login, scope="report"):
    if user_id <= 0 or not login.strip() or len(login.encode()) > 256:
        raise ValueError("Expected an existing account ID and login")
    if not (state / "settings.json").is_file() or state.is_symlink():
        raise ValueError("Expected an initialized desktop profile")
    grant = {"version": 1, "userId": user_id, "login": login}
    filename = {"report": "enterprise-reader.json", "audit": "enterprise-auditor.json"}[scope]
    path = state / filename
    with (state / "enterprise-reader.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if path.is_symlink():
            raise ValueError("Unexpected symlink")
        actual = json.loads(path.read_bytes()) if path.exists() else None
        journal = state / "enterprise-access.sqlite"
        if journal.is_symlink():
            raise ValueError("Unexpected audit journal symlink")
        if not journal.exists():
            os.close(os.open(journal, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600))
        with closing(sqlite3.connect(journal)) as db:
            db.execute("""CREATE TABLE IF NOT EXISTS access_operations(id TEXT PRIMARY KEY, scope TEXT,
                actor_uid INTEGER, user_id INTEGER, login TEXT, previous TEXT, intended TEXT, outcome TEXT, at_ms INTEGER)""")
            # An interrupted write stays uncertain until checked against the authoritative private grant.
            for key, uid, name, intended in db.execute("SELECT id,user_id,login,intended FROM access_operations WHERE scope=? AND outcome='pending'",(scope,)).fetchall():
                match = actual == {"version":1,"userId":uid,"login":name} if intended=="active" else actual is None
                db.execute("UPDATE access_operations SET outcome=? WHERE id=?",("confirmed_on_readback" if match else "unconfirmed",key))
            db.commit()
            if actual is not None and actual != grant:
                raise ValueError("A different account is registered")
            if (action=="grant") == (actual is not None):
                return
            key = str(uuid.uuid4())
            previous, intended = ("active","revoked") if actual else ("","active")
            db.execute("INSERT INTO access_operations VALUES(?,?,?,?,?,?,?,?,?)",
                       (key,scope,os.getuid(),user_id,login,previous,intended,"pending",time.time_ns()//1_000_000))
            db.commit()
            if action == "revoke":
                path.unlink()
            else:
                with tempfile.NamedTemporaryFile(dir=state,delete=False) as staging:
                    staging.write(json.dumps(grant).encode())
                    staging.flush()
                    os.fsync(staging.fileno())
                os.replace(staging.name,path)
            directory=os.open(state,os.O_RDONLY)
            try:
                os.fsync(directory)
            finally:
                os.close(directory)
            db.execute("UPDATE access_operations SET outcome='applied' WHERE id=?",(key,))
            db.commit()


if __name__ == "__main__":
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("action", choices=["grant", "revoke"])
    cli.add_argument("--user-id", type=int, required=True)
    cli.add_argument("--login", required=True)
    cli.add_argument("--profile", type=Path, default=Path.home() / "Library/Application Support/dev.meldloop.workbench/LoopForgeLocal")
    cli.add_argument("--scope", choices=["report","audit"], default="report")
    args = cli.parse_args()
    os.umask(0o077)
    update(args.profile, args.action, args.user_id, args.login, args.scope)
