"""Periodically capture and verify one project's snapshots on a Mac.

The capture executable receives PROJECT, NEW_CIPHERTEXT, NEW_KEY_PATH and must
produce an AES-256-GCM snapshot (12-byte nonce, ciphertext, 16-byte tag)
and a separate file containing its 64-character hexadecimal recovery key.
The restore check receives PROJECT, RECALLED_CIPHERTEXT, KEY_PATH and must
exit successfully only after restoring and reading the expected workbench state.
Both adapters must terminate on failure. No shell or model is involved.
"""
import argparse
import hashlib
import json
import logging
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import time
from uuid import UUID, uuid4

from lfp10_backup_status import DESKTOP_SCOPE, backup_id
from lfp10_backup_status import backup_attempt, save, scheduled_attempts, utcnow


def digest(path):
    with path.open("rb") as file:
        return hashlib.file_digest(file, "sha256").hexdigest()


def verify_ciphertext(source, key_file):
    from cryptography.exceptions import InvalidTag
    from cryptography.hazmat.primitives.ciphers import Cipher, algorithms, modes
    if source.is_symlink() or not source.is_file() or source.stat().st_size <= 28:
        raise ValueError("Expected an encrypted snapshot file")
    if key_file.is_symlink() or not key_file.is_file() or key_file.stat().st_mode & 0o077:
        raise ValueError("Expected a private recovery key")
    key = bytes.fromhex(key_file.read_text().strip())
    if len(key) != 32:
        raise ValueError("Expected a 256-bit recovery key")
    with source.open("rb") as f:
        nonce = f.read(12)
        end = f.seek(-16, os.SEEK_END)
        tag = f.read(16)
        f.seek(12)
        decryptor = Cipher(algorithms.AES(key), modes.GCM(nonce, tag)).decryptor()
        while f.tell() < end:
            block = f.read(min(1024 * 1024, end - f.tell()))
            if not block:
                raise ValueError("Truncated snapshot")
            decryptor.update(block)
        try:
            decryptor.finalize()
        except InvalidTag as err:
            raise ValueError("Snapshot authentication failed") from err


def publish_and_recall(source, destination, fetched, key_file, timeout=150):
    import Foundation as F
    verify_ciphertext(source, key_file)
    parent_url = F.NSURL.fileURLWithPath_(str(destination.parent))
    fields = [F.NSURLIsUbiquitousItemKey, F.NSURLUbiquitousItemIsSharedKey]
    info, _ = parent_url.resourceValuesForKeys_error_(fields, None)
    if not info or not info.get(fields[0]) or fields[1] not in info or info[fields[1]]:
        raise ValueError("Expected a private sync destination")
    expected = digest(source)
    with source.open("rb") as src, destination.open("xb") as dst:
        shutil.copyfileobj(src, dst)
        dst.flush()
        os.fsync(dst.fileno())
    return recall_uploaded(destination, fetched, expected, timeout)

def recall_uploaded(destination, fetched, expected, timeout=150):
    import Foundation as F
    url = F.NSURL.fileURLWithPath_(str(destination))
    fields = [F.NSURLUbiquitousItemIsUploadedKey, F.NSURLUbiquitousItemIsUploadingKey,
              F.NSURLUbiquitousItemHasUnresolvedConflictsKey, F.NSURLUbiquitousItemIsSharedKey]
    deadline = time.monotonic() + timeout
    while True:
        flags, _ = url.resourceValuesForKeys_error_(fields, None)
        if flags and all(k in flags for k in fields):
            uploaded, uploading, conflict, shared = [bool(flags[k]) for k in fields]
            if conflict or shared:
                raise RuntimeError("Unexpected sharing or sync conflict")
            if uploaded and not uploading:
                break
        if time.monotonic() >= deadline:
            raise TimeoutError("OneDrive upload unconfirmed")
        time.sleep(1)
        url = F.NSURL.fileURLWithPath_(str(destination))
    fm = F.NSFileManager.defaultManager()
    ok, _ = fm.evictUbiquitousItemAtURL_error_(url, None)
    before = destination.stat()
    if not ok or before.st_blocks != 0 or not before.st_flags & 0x40000000:
        raise RuntimeError("Could not verify online-only state")
    ok, _ = fm.startDownloadingUbiquitousItemAtURL_error_(url, None)
    if not ok:
        raise RuntimeError("OneDrive download unavailable")
    deadline = time.monotonic() + timeout
    while True:
        try:
            with destination.open("rb") as src, fetched.open("wb") as dst:
                shutil.copyfileobj(src, dst)
            break
        except OSError:
            if time.monotonic() >= deadline:
                raise
            time.sleep(1)
    if digest(fetched) != expected or destination.stat().st_flags & 0x40000000:
        raise RuntimeError("Downloaded checkpoint could not be verified")
    return expected


def verify_restore_adapter(project, archive, key, restore, scope, checksum):
    env = dict(os.environ, MELDLOOP_BACKUP_SCOPE=scope)
    env.pop("MELDLOOP_BACKUP_VALIDATION_FILE", None)
    with tempfile.TemporaryDirectory() as tmp:
        validation = Path(tmp) / "validation.json"
        if scope in ("live_read_only", DESKTOP_SCOPE):
            env["MELDLOOP_BACKUP_VALIDATION_FILE"] = str(validation)
        subprocess.run([restore.absolute(), project, archive, key.absolute()],
                       env=env, check=True, timeout=1800)
        if scope in ("live_read_only", DESKTOP_SCOPE):
            expected = {"project": project, "scope": scope, "sha256": checksum}
            if validation.is_symlink() or not validation.is_file() or validation.stat().st_size > 4096:
                raise ValueError("Missing live recovery validation")
            if json.loads(validation.read_bytes()) != expected:
                raise ValueError("Live recovery validation mismatch")


def backup_once(project, cloud, keys, status, capture, restore, *, scope="settled_tasks"):
    if scope not in ("settled_tasks", "live_read_only", DESKTOP_SCOPE):
        raise ValueError("Unknown recovery scope")
    storage_id = backup_id(project) if scope == DESKTOP_SCOPE else str(UUID(project))
    if scope != DESKTOP_SCOPE:
        project = storage_id
    status_directory = status / "desktop" if scope == DESKTOP_SCOPE else status
    with backup_attempt(status_directory, storage_id) as confirm, tempfile.TemporaryDirectory() as tmp:
        snapshot_id = str(uuid4())
        name = f"{storage_id}-{snapshot_id}"
        staged = Path(tmp) / "snapshot.enc"
        key = keys / (name + ".key")
        captured_at = utcnow()
        capture_env = dict(os.environ, MELDLOOP_BACKUP_SCOPE=scope)
        capture_env.pop("MELDLOOP_BACKUP_VALIDATION_FILE", None)
        subprocess.run([capture.absolute(), project, staged, key], env=capture_env, check=True, timeout=1800)
        fetched = Path(tmp) / "recalled.enc"
        checksum = publish_and_recall(staged, cloud / (name + ".enc"), fetched, key)
        verify_restore_adapter(project, fetched, key, restore, scope, checksum)
        point = confirm(captured_at, snapshot_id=snapshot_id, scope=scope)
        receipt = dict(version=1, project=project, sha256=checksum, **point)
        if scope == DESKTOP_SCOPE:
            receipt.update(version=2, backup_id=storage_id)
        # Publish the portable receipt before moving the service's latest-point pointer.
        save(keys / (name + ".receipt.json"), receipt)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("project")
    for name in ("cloud", "keys", "status", "capture", "restore"):
        parser.add_argument("--"+name, type=Path, required=True)
    parser.add_argument("--scope", choices=("settled_tasks", "live_read_only", DESKTOP_SCOPE), default="settled_tasks",
                        help="Scope implemented by both supplied adapters")
    parser.add_argument("--interval", type=int, default=1800, help="seconds between capture slots")
    parser.add_argument("--count", type=int, help="stop after this many slots")
    parser.add_argument("--expire-desktop", action="store_true",
                        help="prune verified desktop checkpoints older than 30 days after a successful backup")
    args = parser.parse_args()
    if args.expire_desktop and args.scope != DESKTOP_SCOPE:
        parser.error("Desktop retention requires --scope desktop_coordination")
    project = str(args.project)
    cloud = args.cloud.resolve(strict=True)
    keys = args.keys.resolve(strict=True)
    if keys.is_relative_to(cloud) or cloud.is_relative_to(keys) or keys.stat().st_mode & 0o077:
        parser.error("Use a private recovery-key directory outside the sync destination")
    if keys.is_relative_to((Path.home() / "Library/CloudStorage").resolve()):
        parser.error("Recovery key directory is in cloud storage")
    os.umask(0o077)
    failed = False
    for _ in scheduled_attempts(args.interval, args.count):
        try:
            backup_once(project, cloud, keys, args.status, args.capture, args.restore, scope=args.scope)
            if args.expire_desktop:
                from lfp10_desktop_retention import expire_desktop
                try:
                    expire_desktop(project, cloud, keys, args.status, args.restore, apply=True)
                    mapping=os.environ.get("MELDLOOP_DESKTOP_MAPPING")
                    config=json.loads(Path(mapping).read_bytes()) if mapping else {}
                    if config.get("project")==project and config.get("object_cloud"):
                        from lfp10_project_objects import expire_objects
                        expire_objects(project,cloud,keys,args.status,config)
                except (KeyError, TypeError, OSError, ValueError, RuntimeError, subprocess.SubprocessError) as err:
                    failed = True
                    logging.error("Retention failed for %s (%s)", project, type(err).__name__)
        except (OSError, ValueError, RuntimeError, subprocess.SubprocessError) as err:
            failed = True
            logging.error("Checkpoint failed for %s (%s)", project, type(err).__name__)
    return int(failed)


if __name__ == "__main__":
    raise SystemExit(main())
