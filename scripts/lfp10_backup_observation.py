"""Summarize a project's recorded backup attempts, including silent gaps up to now."""
import argparse
from datetime import datetime
import json
from pathlib import Path
from uuid import UUID

from lfp10_backup_status import backup_id, utcnow


def timestamp(value):
    value = datetime.fromisoformat(value)
    if value.tzinfo is None:
        raise ValueError('Expected a timezone-aware receipt time')
    return value


def observe(directory, project, *, now=None, interval=1800):
    now = now or utcnow()
    if not 0 < interval < 3600:
        raise ValueError('Expected the deployed capture interval in seconds')
    history = directory / (project + '.attempts')
    attempts = []
    for file in history.glob('*.json'):
        row = json.loads(file.read_bytes())
        if row['project'] != project or row['phase'] not in ('verified', 'failed', 'running'):
            raise ValueError('Invalid attempt record')
        attempts.append((timestamp(row['started_at']), row))
    attempts.sort(key=lambda entry: entry[0])
    counts = dict(verified=0, failed=0, running=0)
    gaps = []
    max_age = None
    def age(point, end):
        nonlocal max_age
        if point is not None:
            value = (end - timestamp(point['captured_at'])).total_seconds()
            if value < 0:
                raise ValueError('Clock precedes captured data')
            max_age = max(max_age or 0, value)
    last = None
    for i, (start, row) in enumerate(attempts):
        next_start = attempts[i+1][0] if i+1 < len(attempts) else now
        finish = timestamp(row.get('finished_at', row['started_at']))
        if not start <= finish <= next_start:
            raise ValueError('Overlapping attempts or inconsistent observation clock')
        phase = row['phase']
        counts[phase] += 1
        before = row.get('previous_verified') if phase == 'verified' else row.get('last_verified')
        # The old point remains the latest usable one until verification completes.
        age(before or last, finish)
        last = row.get('last_verified') or last
        age(last, next_start)
        seconds = (next_start - start).total_seconds()
        if seconds >= 2 * interval:
            gaps.append(dict(start=start.isoformat(), end=next_start.isoformat(), seconds=seconds))
    start = attempts[0][0] if attempts else None
    return dict(storage_id=project, first_attempt_at=start.isoformat() if start else None,
                observed_until=now.isoformat(), observed_seconds=(now-start).total_seconds() if start else 0,
                attempts=counts, longest_verified_data_age_seconds=max_age,
                last_verified_age_seconds=(now-timestamp(last['captured_at'])).total_seconds() if last else None,
                gaps_at_least_two_intervals=gaps)


if __name__ == '__main__':
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument('project')
    cli.add_argument('--status', type=Path, required=True)
    cli.add_argument('--desktop', action='store_true')
    cli.add_argument('--interval', type=int, default=1800)
    args = cli.parse_args()
    directory = args.status / 'desktop' if args.desktop else args.status
    identifier = backup_id(args.project) if args.desktop else str(UUID(args.project))
    print(json.dumps(observe(directory, identifier, interval=args.interval), indent=2))
