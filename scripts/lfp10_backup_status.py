"""Publish per-project recovery receipts for an operator-controlled backup job."""
from contextlib import contextmanager
from datetime import datetime, timezone
import fcntl
import json
import os
from pathlib import Path
import tempfile
import re
from uuid import UUID, uuid4, uuid5

DESKTOP_SCOPE = 'desktop_coordination'
NAMESPACE = UUID('90ec5336-b26a-4fbc-90e8-488b350cb233')


def backup_id(project):
    if not isinstance(project, str) or not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9._-]{0,63}', project):
        raise ValueError('Invalid desktop project identifier')
    return str(uuid5(NAMESPACE, project))


def utcnow():
    return datetime.now(timezone.utc)


def save(path, record):
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as temp:
        try:
            temp.write(json.dumps(record).encode())
            temp.flush()
            os.fsync(temp.fileno())
            os.replace(temp.name, path)
            directory = os.open(path.parent, os.O_RDONLY)
            try:
                os.fsync(directory)
            finally:
                os.close(directory)
        finally:
            Path(temp.name).unlink(missing_ok=True)


@contextmanager
def backup_attempt(directory, project):
    """Caller supplies the capture time after confirming cloud storage and restoring the bytes."""
    project = str(UUID(project))
    directory = Path(directory)
    directory.mkdir(mode=0o700, parents=True, exist_ok=True)
    path = directory / (project + ".json")
    with (directory / (project + ".lock")).open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        previous = json.loads(path.read_bytes()) if path.exists() else {}
        if previous and previous["project"] != project:
            raise ValueError("Receipt belongs to a different project")
        started = utcnow()
        record = dict(previous, project=project, phase="running", started_at=started.isoformat())
        record.pop("finished_at", None)
        history = directory / (project + ".attempts")
        history.mkdir(mode=0o700, exist_ok=True)
        attempt = history / (str(uuid4()) + ".json")
        save(attempt, record)
        save(path, record)
        verified = None

        def confirm(captured_at, *, snapshot_id=None, scope="settled_tasks"):
            nonlocal verified
            finished = utcnow()
            if scope not in ("settled_tasks", "live_read_only", DESKTOP_SCOPE):
                raise ValueError("Unknown recovery scope")
            if not started <= captured_at <= finished:
                raise ValueError("Invalid backup capture time")
            verified = dict(captured_at=captured_at.isoformat(), verified_at=finished.isoformat(),
                            scope=scope)
            if snapshot_id is not None:
                verified["snapshot_id"] = str(UUID(snapshot_id))
            return verified.copy()

        try:
            yield confirm
            if verified is None:
                raise RuntimeError("Backup has no verified recovery point")
        except BaseException:
            final = dict(record, phase="failed", finished_at=utcnow().isoformat())
            save(path, final)
            save(attempt, final)
            raise
        final = dict(record, phase="verified", last_verified=verified, finished_at=utcnow().isoformat())
        save(path, final)
        # The prior point is only needed for reconstructing data age across attempts.
        if previous.get("last_verified"):
            final["previous_verified"] = previous["last_verified"]
        save(attempt, final)


def scheduled_attempts(interval_seconds, count=None):
    """Yield sequential slots. If a job overruns, skip missed slots instead of bursting."""
    import time
    if not 0 < interval_seconds < 3600 or (count is not None and count < 1):
        raise ValueError("Use a positive interval below one hour and a positive run count")
    due = time.monotonic()
    index = 0
    while count is None or index < count:
        time.sleep(max(0, due - time.monotonic()))
        index += 1
        yield index
        if count == index:
            return
        due = max(due + interval_seconds, time.monotonic())
