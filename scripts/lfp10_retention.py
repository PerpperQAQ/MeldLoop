"""Expire complete project snapshots from a local restic repository at 30 days."""
import argparse
from datetime import datetime, timedelta, timezone
import json
from pathlib import Path
import subprocess
from uuid import UUID


def maintain(repo, project, *, apply=False, binary="restic", now=None):
    repo = Path(repo).resolve(strict=True)
    tag = "meldloop-project-" + str(UUID(str(project)))
    cmd = [binary, "-r", str(repo)]
    snapshots = json.loads(subprocess.check_output([*cmd, "snapshots", "--json", "--tag", tag]))
    current = now or datetime.now(timezone.utc)
    boundary = current - timedelta(days=30)
    keep, expire = [], []
    for record in snapshots:
        if record.get("tags") != [tag]:
            raise ValueError("Snapshot has ambiguous project ownership")
        created = datetime.fromisoformat(record["time"].replace("Z", "+00:00"))
        if created > current:
            raise ValueError("Snapshot time is ahead of the retention clock")
        (expire if created < boundary else keep).append(record["id"])
    if not keep:
        raise ValueError("No recovery point within 30 days; check the backup job before pruning")
    if apply:
        subprocess.run([*cmd, "check", "--read-data"], check=True)
        if expire:
            subprocess.run([*cmd, "forget", *expire], check=True)
        # Also finish reclaiming data if an earlier run stopped after forget.
        subprocess.run([*cmd, "prune"], check=True)
        subprocess.run([*cmd, "check", "--read-data"], check=True)
    return {"project": str(project), "cutoff": boundary.isoformat(), "keep": keep, "expire": expire, "applied": apply}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("repository", type=Path)
    parser.add_argument("project", type=UUID)
    parser.add_argument("--apply", action="store_true")
    args = parser.parse_args()
    print(json.dumps(maintain(args.repository, args.project, apply=args.apply), indent=2))
