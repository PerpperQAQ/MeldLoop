"""Expire verified desktop checkpoints after 30 days, under the backup writer's lock."""
import argparse
from datetime import datetime, timedelta
import fcntl
import json
import os
from pathlib import Path
import subprocess

from lfp10_backup_status import DESKTOP_SCOPE, backup_id, utcnow
from lfp10_onedrive_backup import digest
from lfp10_restore import receipt_identity, restore_checkpoint

RECEIPT = '.receipt.json'
PENDING = '.expiring.json'


def regular(path):
    if path.is_symlink() or not path.is_file():
        raise ValueError(f'Expected a regular file: {path.name}')
    return path


def read(path):
    if regular(path).stat().st_size > 8192:
        raise ValueError('Oversized recovery record')
    return json.loads(path.read_bytes())


def sync_dir(path):
    fd = os.open(path, os.O_RDONLY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def expire_desktop(project, archives, keys, status, restore, *, apply=False, now=None):
    """Use private local receipts as the inventory. Unreceipted bytes are never deletion authority."""
    storage = backup_id(project)
    archives = archives.resolve(strict=True)
    keys = keys.resolve(strict=True)
    if (not archives.is_dir() or not keys.is_dir() or keys.stat().st_mode & 0o077 or
            keys.is_relative_to(archives) or archives.is_relative_to(keys) or
            keys.is_relative_to((Path.home() / 'Library/CloudStorage').resolve())):
        raise ValueError('Expected distinct archive and private recovery directories')
    directory = status / 'desktop'
    now = now or utcnow()
    cutoff = now - timedelta(days=30)
    with regular(directory / (storage + '.lock')).open('r') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        state = read(directory / (storage + '.json'))
        if state.get('project') != storage or state.get('phase') != 'verified':
            raise ValueError('A successful backup is required before pruning')
        point = state['last_verified']
        records = {}
        expired = []
        for suffix in (RECEIPT, PENDING):
            for path in sorted(keys.glob(storage + '-*' + suffix)):
                record = read(path)
                stem, checksum = receipt_identity(project, record)
                if (record['version'] != 2 or path.name != stem + suffix or stem in records):
                    raise ValueError('Conflicting desktop receipt identity')
                captured = datetime.fromisoformat(record['captured_at'])
                verified = datetime.fromisoformat(record['verified_at'])
                if captured.tzinfo is None or verified.tzinfo is None or not captured <= verified <= now:
                    raise ValueError('Invalid receipt clock')
                records[stem] = record
                if captured < cutoff:
                    expired.append((stem, path, checksum))
                elif suffix == PENDING:
                    raise ValueError('Pending expiry inside retention window')
        latest = storage + '-' + point['snapshot_id']
        current = records.get(latest, {})
        if (point.get('scope') != DESKTOP_SCOPE or
                any(current.get(k) != point[k] for k in ('captured_at', 'verified_at', 'scope', 'snapshot_id')) or
                datetime.fromisoformat(point['captured_at']) < cutoff):
            raise ValueError('Latest verified checkpoint missing, stale or inconsistent')
        result = dict(project=project, cutoff=cutoff.isoformat(), latest=point['snapshot_id'],
                      keep=sorted(set(records) - {stem for stem, _, _ in expired}),
                      expire=[stem for stem, _, _ in expired], applied=apply)
        if not apply or not expired:
            return result
        # Re-read the protected point in a clean private target before any deletion.
        if os.environ.get('MELDLOOP_DESKTOP_TARGET'):
            raise ValueError('Unset the recovery target for retention checks')
        restore_checkpoint(project, keys / (latest + RECEIPT), archives, keys, restore)
        # Preflight the whole batch. A pending receipt survives interruption and authorizes retry.
        for stem, path, checksum in expired:
            archive = archives / (stem + '.enc')
            key = keys / (stem + '.key')
            for part in (archive, key):
                if path.name.endswith(RECEIPT) or os.path.lexists(part):
                    regular(part)
            if archive.exists() and digest(archive) != checksum:
                raise ValueError('Expired archive checksum mismatch')
        for stem, path, _ in expired:
            pending = keys / (stem + PENDING)
            if path != pending:
                path.rename(pending)
                sync_dir(keys)
            (archives / (stem + '.enc')).unlink(missing_ok=True)
            sync_dir(archives)
            (keys / (stem + '.key')).unlink(missing_ok=True)
            sync_dir(keys)
            pending.unlink()
            sync_dir(keys)
        return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('project')
    for name in ('archives', 'keys', 'status', 'restore'):
        parser.add_argument('--' + name, type=Path, required=True)
    parser.add_argument('--apply', action='store_true', help='delete the listed expired checkpoints')
    args = parser.parse_args()
    try:
        print(json.dumps(expire_desktop(**vars(args)), indent=2))
    except (ValueError, OSError, KeyError, TypeError, subprocess.SubprocessError) as error:
        parser.exit(1, f'Retention failed: {error}\n')


if __name__ == '__main__':
    main()
