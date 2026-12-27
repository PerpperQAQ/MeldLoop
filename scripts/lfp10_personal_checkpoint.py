#!/usr/bin/env python3
"""Personal desktop checkpoint using verified reusable Git packs and charged-by-change cloud storage."""
import base64
import hashlib
import json
import os
from pathlib import Path
import re
import sys
import tempfile
from cryptography.hazmat.primitives.ciphers.aead import AESGCM
from lfp10_backup_status import backup_id,DESKTOP_SCOPE,save
from lfp10_desktop_rows import validate
from lfp10_desktop_review import pack_reviews,restore_reviews
from lfp10_desktop_snapshot import materialize_rows,safe_path
from lfp10_personal_mysql import personal_rows
from lfp10_project_objects import ProjectObjects,encoded,sha
from lfp10_tracked_worktree import state,code_point,restore_code,check_secrets,git

FORMAT='meldloop.personal.coordination.1'
def pending_refs(project,rows,config):
    pending={}
    for check in rows['checks']:
        if check[5]!='assigned':continue
        path=Path(config['review_registry'])/'pending'/sha((project+'\n'+check[0]).encode())
        if path.is_file() and not path.is_symlink():
            ref=path.read_text().strip()
            if not re.fullmatch('[0-9a-f]{64}',ref):raise ValueError('Invalid pending review')
            pending[check[0]]=ref
        elif check[0] in config.get('required_pending',[]):
            raise ValueError('Required pending review is missing')
    return pending

def capture(project,archive,key,config,store):
    roots={rid:(Path(config['root'])/safe_path(rel)).resolve(strict=True) for rid,rel in config['repositories'].items()}
    before={rid:state(root) for rid,root in roots.items()}
    rows=personal_rows(project,config)
    validate(project,rows)
    if {r[0] for r in rows['repos']}!=set(roots):raise ValueError('Project repository mapping changed')
    for row in rows['repos']:
        if Path(row.pop()).resolve(strict=True)!=roots[row[0]]:raise ValueError('Registered local repository changed')
    pending=pending_refs(project,rows,config)
    reviews=pack_reviews(project,rows,config['review_registry'],[64<<20],pending)
    if before!={rid:state(root) for rid,root in roots.items()} or pending!=pending_refs(project,rows,config):
        raise ValueError('Concurrent worktree or review change; preserve previous point')
    check_secrets(encoded(rows))
    for kind in reviews.values():
        for data in kind.values():check_secrets(base64.b64decode(data))
    for cid,ref in pending.items():
        manifest=json.loads(base64.b64decode(reviews['manifests'][ref]));c=manifest['components']
        repo=c['repository']
        for commit in c['task_commits'].values():git(roots[repo],'merge-base','--is-ancestor',commit,c['main_commit'])
        git(roots[repo],'merge-base','--is-ancestor',c['main_commit'],before[repo]['head'])
    code={rid:code_point(roots[rid],snap,store,config.get('reviewed_test_urls',[])) for rid,snap in before.items()}
    review_ref=store.put(encoded(reviews))
    payload=dict(format=FORMAT,project=project,rows=rows,repositories=code,pending=pending,reviews=review_ref)
    secret=AESGCM.generate_key(bit_length=256);nonce=os.urandom(12)
    with key.open('x') as f:f.write(secret.hex())
    key.chmod(0o600)
    with archive.open('xb') as f:f.write(nonce+AESGCM(secret).encrypt(nonce,encoded(payload),None))
    save(key.with_suffix('.objects.json'),dict(project=project,objects=sorted(store.used),new_object_bytes=store.new_bytes,point_bytes=archive.stat().st_size))

def restore(project,archive,key,config,store):
    cipher=archive.read_bytes()
    payload=json.loads(AESGCM(bytes.fromhex(key.read_text().strip())).decrypt(cipher[:12],cipher[12:],None))
    if payload['project']!=project or payload['format']!=FORMAT:raise ValueError('Wrong project checkpoint')
    rows=payload['rows'];validate(project,rows)
    if {row[0] for row in rows['repos']}!=set(payload['repositories']):raise ValueError('Missing project repositories')
    requested=os.environ.get('MELDLOOP_DESKTOP_TARGET')
    with tempfile.TemporaryDirectory(dir=Path(requested).parent if requested else None) as tmp:
        stage=Path(tmp)/'restored';stage.mkdir(mode=0o700)
        materialize_rows(project,rows,stage)
        pending=payload['pending']
        reviews=json.loads(store.read(payload['reviews']))
        restore_reviews(project,rows,reviews,stage,pending)
        for cid,ref in pending.items():
            pointer=stage/'review-registry/pending'/sha((project+'\n'+cid).encode())
            pointer.parent.mkdir(exist_ok=True);pointer.write_text(ref+'\n')
        for rid,point in payload['repositories'].items():
            restore_code(stage/'repositories'/backup_id(rid),point,store)
        for cid,ref in pending.items():
            c=json.loads((stage/'review-registry/manifests'/ref).read_bytes())['components']
            bare=stage/'repositories'/backup_id(c['repository'])/'history.git'
            for commit in c['task_commits'].values():git(bare,'merge-base','--is-ancestor',commit,c['main_commit'])
            git(bare,'merge-base','--is-ancestor',c['main_commit'],'HEAD')
        if requested:
            target=Path(requested);target.mkdir(mode=0o700)
            try:stage.replace(target)
            except BaseException:target.rmdir();raise
    with Path(os.environ['MELDLOOP_BACKUP_VALIDATION_FILE']).open('x') as f:
        json.dump(dict(scope=DESKTOP_SCOPE,project=project,sha256=sha(cipher)),f)

if __name__=='__main__':
    os.umask(0o077)
    project,archive,key=sys.argv[1:];config=json.loads(Path(os.environ['MELDLOOP_DESKTOP_MAPPING']).read_bytes())
    if project!=config['project']:raise SystemExit('Project mapping mismatch')
    action=restore if os.environ.get('MELDLOOP_BACKUP_VALIDATION_FILE') else capture
    action(project,Path(archive),Path(key),config,ProjectObjects(config))
