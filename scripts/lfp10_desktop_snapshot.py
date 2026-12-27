#!/usr/bin/env python3
"""Operator adapter for capture and read-only restoration of one desktop project."""
import base64
import hashlib
import json
import os
from pathlib import Path
import shutil
import sqlite3
import subprocess
import sys
import tempfile

from cryptography.hazmat.primitives.ciphers.aead import AESGCM
from lfp10_backup_status import DESKTOP_SCOPE, backup_id
from lfp10_desktop_rows import MAX_BYTES, QUERIES, read_rows, validate
from lfp10_desktop_review import pack_reviews, restore_reviews
from lfp10_live_capture import stage_live_snapshot

# Keep host configuration, remote URLs, hooks, unreferenced Git objects, private
# conversations and personal credentials out of the portable artifact.
LEGACY_FORMAT = 'meldloop.desktop.coordination.v1'
FORMAT = 'meldloop.desktop.coordination.v2'


def git(directory, *args):
    env = {k: os.environ[k] for k in ('PATH', 'TMPDIR', 'SYSTEMROOT') if k in os.environ}
    env.update(GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL=os.devnull, GIT_NO_REPLACE_OBJECTS='1',
               GIT_TERMINAL_PROMPT='0', GIT_ALLOW_PROTOCOL='file', GIT_TEMPLATE_DIR='')
    return subprocess.check_output(['git', '-c', 'core.hooksPath='+os.devnull, '-C', directory, *args], env=env, timeout=120)


def safe_path(name):
    p = Path(name)
    if not p.parts or p.is_absolute() or p.as_posix() != name or '..' in p.parts or any(s.casefold() == '.git' for s in p.parts):
        raise ValueError('Unsafe file path')
    return p


def encode_file(path, remaining):
    size = path.stat().st_size
    remaining[0] -= size
    if remaining[0] < 0:
        raise ValueError('Desktop archive exceeds limit')
    return base64.b64encode(path.read_bytes()).decode('ascii')


def pack_repo(checkout, temp, remaining):
    original = checkout / '.git'
    # Run Git only against a new bare repository with known configuration.
    # Shared object stores, linked worktrees and submodules need separate mappings.
    if not original.is_dir() or (original/'objects/info/alternates').exists() or (original/'objects/info/http-alternates').exists():
        raise ValueError('Expected an independent Git repository')
    bare = temp/'bare'
    git(temp, 'init', '--quiet', '--bare', str(bare))
    for name in ('objects', 'refs'):
        shutil.copytree(original/name, bare/name, dirs_exist_ok=True)
    for name in ('HEAD', 'packed-refs'):
        if (original/name).exists():
            shutil.copyfile(original/name, bare/name)
    head = git(bare, 'rev-parse', '--verify', 'HEAD^{commit}').decode().strip()
    bundle = temp/'history.bundle'
    git(bare, 'bundle', 'create', str(bundle), 'HEAD')
    files = {}
    for record in git(bare, 'ls-tree', '-rz', '--full-tree', head).split(b'\0'):
        if not record:
            continue
        meta, name = record.split(b'\t', 1)
        if meta.split()[0] not in (b'100644', b'100755'):
            raise ValueError('Unsupported tracked file type')
        name = name.decode('utf8')
        path = checkout/safe_path(name)
        files[name] = [path.stat().st_mode & 0o777, encode_file(path, remaining)] if path.is_file() else None
    return {'head': head, 'bundle': encode_file(bundle, remaining), 'files': files}


def capture(project, archive, key):
    mapping = json.loads(Path(os.environ['MELDLOOP_DESKTOP_MAPPING']).read_bytes())
    if mapping['project'] != project:
        raise ValueError('Mapping belongs to a different project')
    root = Path(mapping['root']).resolve(strict=True)
    paths = {repo: safe_path(rel) for repo, rel in mapping['repositories'].items()}
    with tempfile.TemporaryDirectory() as tmp:
        temp = Path(tmp)
        if paths:
            stage = temp/'cut'
            stage_live_snapshot(root, paths.values(), stage, [sys.executable, Path(__file__).with_name('lfp10_desktop_rows.py'), project])
            rows = json.loads((stage/'database.sql').read_bytes())
        else:
            rows = read_rows(project)
        validate(project, rows)
        if {r[0] for r in rows['repos']} != set(paths):
            raise ValueError('Repository mapping is incomplete')
        repositories = {}
        remaining = [MAX_BYTES//2]
        for row in rows['repos']:
            rid, _, _, local = row
            if local and Path(local).resolve() != root/paths[rid]:
                raise ValueError('Repository path mismatch')
            with tempfile.TemporaryDirectory(dir=temp) as work:
                repositories[rid] = pack_repo(stage/paths[rid], Path(work), remaining)
            row.pop()  # Absolute source path is not portable.
        registry = mapping.get('review_registry') or os.getenv('MELDLOOP_DESKTOP_REVIEW_REGISTRY')
        reviews = pack_reviews(project, rows, registry, remaining)
        data = json.dumps(dict(format=FORMAT, project=project, rows=rows, repositories=repositories,
                               review_objects=reviews), ensure_ascii=False).encode()
        if len(data) > MAX_BYTES:
            raise ValueError('Desktop archive exceeds limit')
        secret = AESGCM.generate_key(bit_length=256)
        nonce = os.urandom(12)
        cipher = nonce + AESGCM(secret).encrypt(nonce, data, None)
        with key.open('x') as f:
            key.chmod(0o600)
            f.write(secret.hex())
        with archive.open('xb') as f:
            f.write(cipher)


# This private recovery DB contains historical facts. There is deliberately no
# member login, execution worker, credential table or mutable service attached.
COLUMNS = {
    'projects': 'id name owner default_repo', 'users': 'id login name', 'members': 'project user role',
    'repos': 'id project name', 'threads': 'id project', 'issues': 'id project number title status owner description repo repos thread',
    'comments': 'id issue body author_type author', 'checks': 'id project reviewer left_issue right_issue state sources result decision digest updated',
}
JSON_COLS = {'issues': {8}, 'checks': {6, 7, 8}}


def materialize_rows(project, rows, target):
    db = target/'coordination.sqlite'
    with sqlite3.connect(db) as conn:
        for table, columns in COLUMNS.items():
            names = columns.split()
            conn.execute(f'CREATE TABLE {table} ({",".join(names)})')
            for row in rows[table]:
                values = [json.dumps(v, ensure_ascii=False) if i in JSON_COLS.get(table, ()) else v for i,v in enumerate(row)]
                conn.execute(f'INSERT INTO {table} VALUES ({",".join("?" for _ in names)})', values)
    conn.close()
    db.chmod(0o400)
    with sqlite3.connect(db.as_uri()+'?mode=ro&immutable=1', uri=True) as reader:
        loaded = {}
        for table in QUERIES:
            loaded[table] = [[json.loads(v) if i in JSON_COLS.get(table, ()) else v for i,v in enumerate(row)]
                             for row in reader.execute(f'SELECT * FROM {table} ORDER BY rowid')]
    reader.close()
    validate(project, loaded)
    if loaded != rows:
        raise ValueError('Recovery database differs from archive')


def materialize(project, data, target):
    if data['format'] not in (LEGACY_FORMAT, FORMAT) or data['project'] != project:
        raise ValueError('Desktop archive project or version mismatch')
    rows = data['rows']
    validate(project, rows)
    if set(data['repositories']) != {r[0] for r in rows['repos']}:
        raise ValueError('Missing repository files')
    if data['format'] == FORMAT:
        restore_reviews(project, rows, data['review_objects'], target)
    materialize_rows(project, rows, target)
    for rid, repo in data['repositories'].items():
        # Directory name derived from an ID, never interpreted as a host path.
        destination = target/'repositories'/backup_id(rid)
        destination.mkdir(parents=True)
        bundle = destination/'history.bundle'
        bundle.write_bytes(base64.b64decode(repo['bundle'], validate=True))
        bare = destination/'history.git'
        git(destination, 'clone', '--quiet', '--bare', '--', str(bundle), str(bare))
        if git(bare, 'rev-parse', '--verify', 'HEAD^{commit}').decode().strip() != repo['head']:
            raise ValueError('Repository head mismatch')
        git(bare, 'fsck', '--full', '--no-dangling')
        expected = git(bare, 'ls-tree', '-rz', '--name-only', 'HEAD').decode().split('\0')[:-1]
        if set(repo['files']) != set(expected):
            raise ValueError('Missing tracked working file')
        for name, saved in repo['files'].items():
            p = destination/'files'/safe_path(name)
            if saved is not None:
                mode, payload = saved
                raw = base64.b64decode(payload, validate=True)
                p.parent.mkdir(parents=True, exist_ok=True)
                with p.open('xb') as f:
                    f.write(raw)
                if p.read_bytes() != raw:
                    raise ValueError('Recovered file differs')
                p.chmod(mode & 0o555)


def restore(project, archive, key):
    if archive.stat().st_size > MAX_BYTES + 28:
        raise ValueError('Oversized desktop archive')
    cipher = archive.read_bytes()
    data = json.loads(AESGCM(bytes.fromhex(key.read_text().strip())).decrypt(cipher[:12], cipher[12:], None))
    requested = os.environ.get('MELDLOOP_DESKTOP_TARGET')
    parent = Path(requested).absolute().parent if requested else None
    with tempfile.TemporaryDirectory(dir=parent) as tmp:
        stage = Path(tmp)/'recovered'
        stage.mkdir(mode=0o700)
        materialize(project, data, stage)
        if requested:
            # Reserve the path exclusively before publication. Reject existing directories.
            target = Path(requested).absolute()
            target.mkdir(mode=0o700)
            try:
                stage.replace(target)
            except BaseException:
                target.rmdir()
                raise
    proof = dict(scope=DESKTOP_SCOPE, project=project, sha256=hashlib.sha256(cipher).hexdigest())
    with Path(os.environ['MELDLOOP_BACKUP_VALIDATION_FILE']).open('x') as f:
        json.dump(proof, f)


if __name__ == '__main__':
    os.umask(0o077)
    _, project, archive, key = sys.argv
    backup_id(project)
    if os.environ.get('MELDLOOP_BACKUP_SCOPE') != DESKTOP_SCOPE:
        raise ValueError('Incorrect desktop recovery scope')
    action = restore if 'MELDLOOP_BACKUP_VALIDATION_FILE' in os.environ else capture
    action(project, Path(archive), Path(key))
