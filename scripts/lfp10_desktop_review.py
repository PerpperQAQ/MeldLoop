"""Copy only immutable review objects referenced by this project's closed decisions."""
import base64
import hashlib
import json
import re
from pathlib import Path


def verify_object(identifier, raw, limit):
    if not 0 < len(raw) <= limit or hashlib.sha256(raw).hexdigest() != identifier:
        raise ValueError('Missing or damaged fixed review object')
    return raw


def visit_reviews(project, rows, load, pending=None):
    pending = pending or {}
    if not set(pending) <= {row[0] for row in rows['checks'] if row[5]=='assigned'}:
        raise ValueError("Pending review outside project assignments")
    repos = {row[0] for row in rows['repos']}
    required = {'manifests': set(), 'blobs': set()}

    def fetch(kind, identifier):
        if not isinstance(identifier, str) or not re.fullmatch('[a-f0-9]{64}', identifier):
            raise ValueError('Invalid review object ID')
        required[kind].add(identifier)
        return load(kind, identifier, 65536 if kind == 'manifests' else 8 << 20)

    for row in rows['checks']:
        if row[5] != 'closed' and row[0] not in pending:
            continue
        sources, decision = row[6], row[8]
        closure = decision.get('closure')
        bundle = closure['bundle'] if closure else pending[row[0]]
        manifest = json.loads(fetch('manifests', bundle))
        components = manifest['components']
        tasks = {t['issueId'] for t in decision['tasks']}
        if (components['project'] != project or components['decision'] != row[0] or
                components['revision'] != 1 or components['repository'] not in repos or
                (closure and (components['main_commit'] != closure['main'] or components['task_commits'] != closure['commits'])) or
                set(components['task_commits']) != tasks or sorted(components['rule_refs']) != sorted(s['ref'] for s in sources)):
            raise ValueError('Fixed review does not match the closed decision')
        names = {c['name'] for c in manifest['checks']}
        if (not ({'fullstack'} | {'task/'+t for t in tasks}) <= names or len(names) != len(manifest['checks']) or
                any(c['state'] != 'passed' for c in manifest['checks']) or
                set(components['files']) != {'web', 'api', 'environment', 'migration', 'seed'}):
            raise ValueError('Incomplete fixed review')
        for ref in [*components['files'].values(), manifest['page_snapshot'], manifest['api_response'],
                    *(c['log'] for c in manifest['checks'])]:
            fetch('blobs', ref)
    return required


def pack_reviews(project, rows, registry, remaining, pending=None):
    objects = {'manifests': {}, 'blobs': {}}

    def load(kind, identifier, limit):
        if not registry:
            raise ValueError('Set review_registry in the project mapping for closed decisions')
        path = Path(registry)/kind/identifier
        if path.is_symlink() or not path.is_file():
            raise ValueError('Missing fixed review object')
        with path.open('rb') as f:
            raw = verify_object(identifier, f.read(limit + 1), limit)
        if identifier not in objects[kind]:
            remaining[0] -= len(raw)
            if remaining[0] < 0:
                raise ValueError('Desktop archive exceeds limit')
            objects[kind][identifier] = base64.b64encode(raw).decode('ascii')
        return raw

    visit_reviews(project, rows, load, pending)
    return objects


def restore_reviews(project, rows, objects, target, pending=None):
    def load(kind, identifier, limit):
        raw = verify_object(identifier, base64.b64decode(objects[kind][identifier], validate=True), limit)
        path = target/'review-registry'/kind/identifier
        if not path.exists():
            path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
            with path.open('xb') as f:
                f.write(raw)
            path.chmod(0o400)
        return raw

    required = visit_reviews(project, rows, load, pending)
    if set(required) != set(objects) or any(set(objects[k]) != ids for k, ids in required.items()):
        raise ValueError('Unreferenced fixed review objects')
