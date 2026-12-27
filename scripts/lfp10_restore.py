"""Verify one checkpoint using the operator's trusted receipt and restore adapter."""
import argparse
from datetime import datetime
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
from uuid import UUID

from lfp10_backup_status import DESKTOP_SCOPE, backup_id
from lfp10_onedrive_backup import digest, verify_ciphertext, verify_restore_adapter


def receipt_identity(project, receipt):
    if not isinstance(receipt, dict) or type(receipt.get("version")) is not int:
        raise ValueError("Invalid portable receipt")
    if receipt.get("project") != project:
        raise ValueError("Recovery receipt project mismatch")
    if receipt["version"] == 2 and receipt.get("scope") == DESKTOP_SCOPE:
        storage_id = backup_id(project)
        if receipt.get("backup_id") != storage_id:
            raise ValueError("Desktop backup identifier mismatch")
    elif receipt["version"] == 1 and receipt.get("scope") in ("settled_tasks", "live_read_only"):
        storage_id = str(UUID(project))
        if storage_id != project:
            raise ValueError("Invalid project UUID")
    else:
        raise ValueError("Unsupported receipt version or scope")
    snapshot_id = receipt.get("snapshot_id")
    if not isinstance(snapshot_id, str) or str(UUID(snapshot_id)) != snapshot_id:
        raise ValueError("Expected a canonical snapshot ID")
    checksum = receipt.get("sha256")
    if not isinstance(checksum, str) or not re.fullmatch(r"[a-f0-9]{64}", checksum):
        raise ValueError("Invalid snapshot checksum")
    name = f"{storage_id}-{snapshot_id}"
    return name, checksum


def restore_checkpoint(project, receipt_path, archives, keys, restore):
    receipt = json.loads(receipt_path.read_bytes())
    name, checksum = receipt_identity(project, receipt)
    source = archives / (name + ".enc")
    key = keys / (name + ".key")
    if source.is_symlink() or not source.is_file():
        raise ValueError("Expected the named encrypted snapshot")
    with tempfile.TemporaryDirectory() as tmp:
        # The adapter must read the same bytes that passed the digest and GCM checks.
        local = Path(tmp) / "snapshot.enc"
        shutil.copyfile(source, local)
        if digest(local) != checksum:
            raise ValueError("Snapshot checksum mismatch")
        verify_ciphertext(local, key)
        verify_restore_adapter(project, local, key, restore, receipt["scope"], checksum)
    return {"project": project, "snapshot_id": receipt["snapshot_id"], "sha256": checksum,
            "restored_at": datetime.now().astimezone().isoformat()}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("project")
    for name in ("receipt", "archives", "keys", "restore"):
        parser.add_argument("--" + name, type=Path, required=True)
    args = parser.parse_args()
    os.umask(0o077)
    try:
        project = args.project
        if json.loads(args.receipt.read_bytes()).get("version") == 1:
            project = str(UUID(project))
        result = restore_checkpoint(project, args.receipt, args.archives, args.keys, args.restore)
    except (ValueError, OSError, subprocess.SubprocessError) as error:
        parser.exit(1, f"Restore failed: {error}\n")
    print(json.dumps(result))


if __name__ == "__main__":
    main()
