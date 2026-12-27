"""Pack only objects reachable from the project's HEAD and overlay tracked worktree changes."""
import base64
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import tempfile
from lfp10_project_objects import sha,encoded
from lfp10_desktop_snapshot import safe_path

def git(root,*args,data=None):
    env=dict(PATH='/usr/bin:/bin',GIT_CONFIG_GLOBAL='/dev/null',GIT_CONFIG_NOSYSTEM='1',GIT_NO_REPLACE_OBJECTS='1',GIT_TERMINAL_PROMPT='0',GIT_OPTIONAL_LOCKS='0',GIT_ALLOW_PROTOCOL='file',GIT_TEMPLATE_DIR='')
    return subprocess.check_output(['git','-c','core.hooksPath=/dev/null','-C',root,*args],input=data,env=env,timeout=180)

def tree(root,head):
    items={}
    for record in git(root,'ls-tree','-rz','--full-tree',head).split(b'\0')[:-1]:
        meta,raw_name=record.split(b'\t',1);mode,kind,oid=meta.decode().split()
        name=raw_name.decode()
        safe_path(name)
        if kind!='blob' or mode not in ('100644','100755','120000'):raise ValueError('Unsupported tracked entry')
        items[name]=(mode,oid)
    return items

def tracked_file(root,name):
    fd=os.open(root,os.O_DIRECTORY|os.O_NOFOLLOW)
    try:
        for part in Path(name).parts[:-1]:
            child=os.open(part,os.O_DIRECTORY|os.O_NOFOLLOW,dir_fd=fd);os.close(fd);fd=child
        leaf=Path(name).name
        s=os.stat(leaf,dir_fd=fd,follow_symlinks=False)
        if stat.S_ISLNK(s.st_mode):return '120000',os.readlink(leaf,dir_fd=fd).encode()
        if not stat.S_ISREG(s.st_mode):raise ValueError('Unsupported working entry')
        with os.fdopen(os.open(leaf,os.O_NOFOLLOW|os.O_RDONLY|os.O_NONBLOCK,dir_fd=fd),'rb') as f:
            raw=f.read()
            if (s.st_ino,s.st_dev,s.st_ctime_ns,s.st_size)!=(os.fstat(f.fileno()).st_ino,os.fstat(f.fileno()).st_dev,os.fstat(f.fileno()).st_ctime_ns,len(raw)):
                raise ValueError('Tracked file changed while reading')
        return ('100755' if s.st_mode & 0o111 else '100644'),raw
    except FileNotFoundError:return None,None
    finally:os.close(fd)

def state(root):
    head=git(root,'rev-parse','--verify','HEAD^{commit}').strip().decode()
    try:
        git(root,'diff-index','--cached','--quiet',head,'--')
    except subprocess.CalledProcessError as e:
        raise ValueError('Staged Git changes: preserve the previous point until the index has been committed or unstaged') from e
    items=tree(root,head);changed={}; stamp=hashlib.sha256()
    paths={root}
    for name in items:
        p=root/name
        paths.add(p)
        while p.parent!=root:
            p=p.parent;paths.add(p)
    for ref in ['index','HEAD','packed-refs','shallow']:
        path=Path(git(root,'rev-parse','--git-path',ref).decode().strip())
        paths.add(root/path)
    cut=hashlib.sha256()
    for p in sorted(paths):
        try:
            st=p.lstat(); value=[st.st_dev,st.st_ino,st.st_mode,st.st_ctime_ns,st.st_size]
        except FileNotFoundError:value=None
        cut.update(encoded([os.fspath(p),value])+b'\n')
    for name,(mode,oid) in items.items():
        actual,raw=tracked_file(root,name)
        real=hashlib.sha1(b'blob '+str(len(raw)).encode()+b'\0'+raw).hexdigest() if raw is not None else None
        stamp.update(encoded([name,actual,real])+b'\n')
        if mode!=actual or oid!=real:
            changed[name]=None if raw is None else [actual,base64.b64encode(raw).decode()]
    boundary=root/Path(git(root,'rev-parse','--git-path','shallow').decode().strip())
    shallow=sorted(set(boundary.read_text().splitlines()) & set(git(root,'rev-list',head).decode().splitlines())) if boundary.exists() else []
    return dict(head=head,tree=stamp.hexdigest(),changed=changed,cut=cut.hexdigest(),shallow=shallow)

def reachable(root,head):
    return set(git(root,'rev-list','--objects','--no-object-names',head).decode().splitlines())

def check_secrets(raw, allow_urls=()):
    # Credential-bearing URLs in upstream's redaction unit tests are fixed dummy strings.
    for m in re.finditer(rb'\b(?:sk-(?:proj-|ant-api\d\d-)?[A-Za-z0-9_-]{24,}|gh[pousr]_[A-Za-z0-9_]{30,}|github_pat_[A-Za-z0-9_]{44,}|xox[baprs]-[A-Za-z0-9-]{22,}|AKIA[0-9A-Z]{16}|AIza[A-Za-z0-9_-]{35})\b|-----BEGIN (?:RSA |OPENSSH |EC |DSA |ENCRYPTED )?PRIVATE KEY-----|https?://[^/\s:@]{2,40}:[A-Za-z0-9._!+-]{12,80}@',raw):
        if sha(m[0]) not in allow_urls:raise ValueError('Credential-shaped material found; review the project scope locally')

def code_point(root, snapshot, store, allowed):
    objs=reachable(root,snapshot['head']);need=set(objs);packs=[]
    for path in sorted(store.keys.glob('*.json')):
        ids=set(json.loads(path.read_bytes()).get('git_objects',[]))
        if ids and ids<=objs and ids & need:
            store.read(path.stem)
            packs.append(path.stem);need-=ids
    for path in sorted(store.keys.glob('*.upload')):
        record=json.loads(path.read_bytes());ids=set(record.get('git_objects',[]))
        if ids and ids<=objs and ids & need:
            packs.append(store.resume(record));need-=ids
    if need:
        lines=''.join(x+'\n' for x in sorted(need)).encode()
        with tempfile.TemporaryFile() as request:
            request.write(lines);request.seek(0)
            with subprocess.Popen(['git','-C',root,'--no-replace-objects','cat-file','--batch'],stdin=request,stdout=subprocess.PIPE) as proc:
                for oid in sorted(need):
                    ident,kind,size=proc.stdout.readline().split()
                    if ident.decode()!=oid:raise ValueError('Git object missing')
                    raw=proc.stdout.read(int(size));proc.stdout.read(1)
                    check_secrets(raw,allowed)
                if proc.wait()!=0:raise ValueError('Git object read failed')
        pack=git(root,'pack-objects','--stdout','--no-reuse-delta',data=lines)
        packs.append(store.put(pack,dict(git_objects=sorted(need))))
    for delta in snapshot['changed'].values():
        if delta:check_secrets(base64.b64decode(delta[1]))
    return dict(head=snapshot['head'],tree=snapshot['tree'],shallow=snapshot['shallow'],packs=packs,objects_digest=sha(encoded(sorted(objs))),
                overlay=store.put(encoded(snapshot['changed'])) if snapshot['changed'] else None)

def restore_code(directory,point,store):
    directory.mkdir(parents=True)
    bare=directory/'history.git';git(directory,'init','-q','--bare',str(bare))
    for ref in point['packs']:git(bare,'index-pack','--stdin',data=store.read(ref))
    head=point['head']
    if not re.fullmatch('[0-9a-f]{40}',head):raise ValueError('Invalid commit')
    git(bare,'update-ref','refs/heads/recovered',head);git(bare,'symbolic-ref','HEAD','refs/heads/recovered')
    if point.get('shallow'):
        if not all(re.fullmatch('[0-9a-f]{40}',x) for x in point['shallow']):raise ValueError('Invalid shallow boundary')
        (bare/'shallow').write_text(''.join(x+'\n' for x in point['shallow']))
    git(bare,'fsck','--full','--no-dangling')
    if sha(encoded(sorted(reachable(bare,head))))!=point['objects_digest']:raise ValueError('History differs')
    files=(directory/'files').resolve();files.mkdir()
    # git archive --worktree-attributes may omit files. Use the tree itself.
    overlay=json.loads(store.read(point['overlay'])) if point['overlay'] else {}
    items=tree(bare,head)
    if not set(overlay)<=set(items):raise ValueError('Overlay contains untracked paths')
    stamp=hashlib.sha256()
    with tempfile.TemporaryFile() as feed:
        feed.write(''.join(oid+'\n' for mode,oid in items.values()).encode());feed.seek(0)
        with subprocess.Popen(['git','--git-dir',bare,'cat-file','--batch'],stdin=feed,stdout=subprocess.PIPE) as proc:
            for name,(mode,oid) in items.items():
                ident,kind,size=proc.stdout.readline().split();raw=proc.stdout.read(int(size));proc.stdout.read(1)
                if ident.decode()!=oid or kind!=b'blob':raise ValueError('Tree differs')
                if name in overlay:
                    delta=overlay[name]
                    if delta is None:stamp.update(encoded([name,None,None])+b'\n');continue
                    mode,raw=delta[0],base64.b64decode(delta[1],validate=True)
                p=files/safe_path(name)
                if not p.parent.resolve().is_relative_to(files):raise ValueError('Invalid output path')
                p.parent.mkdir(parents=True,exist_ok=True)
                if mode=='120000':
                    link=os.fsdecode(raw)
                    if Path(link).is_absolute() or not (p.parent/link).resolve().is_relative_to(files):raise ValueError('Link leaves recovery tree')
                    os.symlink(link,p)
                elif mode in ('100644','100755'):
                    with p.open('xb') as f:f.write(raw)
                    p.chmod(0o555 if mode=='100755' else 0o444)
                else:raise ValueError('Unknown working mode')
                realmode,actual=tracked_file(files,name)
                stamp.update(encoded([name,realmode,hashlib.sha1(b'blob '+str(len(actual)).encode()+b'\0'+actual).hexdigest()])+b'\n')
            if proc.wait()!=0:raise ValueError('Recovery tree read failed')
    if stamp.hexdigest()!=point['tree']:raise ValueError('Working files differ')
