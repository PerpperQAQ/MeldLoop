"""Project-private encrypted immutable objects, verified through the existing File Provider transport."""
import hashlib
import json
import os
from pathlib import Path
import re
import tempfile
import time
import fcntl
import zlib
from cryptography.hazmat.primitives.ciphers.aead import AESGCM
from lfp10_onedrive_backup import publish_and_recall,recall_uploaded,digest
from lfp10_backup_status import save

def sha(raw):return hashlib.sha256(raw).hexdigest()

def encoded(data):return json.dumps(data,sort_keys=True,separators=(',',':'),ensure_ascii=False).encode()

class ProjectObjects:
    def __init__(self, config):
        self.cloud=Path(config['object_cloud'])
        self.keys=Path(config['object_keys'])
        self.cloud.mkdir(mode=0o700,parents=True,exist_ok=True)
        self.keys.mkdir(mode=0o700,parents=True,exist_ok=True)
        self.project=config['project']
        self.limit=config['object_budget_bytes']
        self.new_bytes=0
        self.used=set()

    def read(self, ref):
        if not re.fullmatch('[0-9a-f]{64}',ref):raise ValueError('Invalid object reference')
        record=json.loads((self.keys/(ref+'.json')).read_bytes())
        path=self.cloud/(ref+'.enc')
        if path.is_symlink() or path.stat().st_size!=record['size']:raise ValueError('Missing or altered project object')
        cipher=path.read_bytes()
        if sha(cipher)!=ref:raise ValueError('Encrypted object differs')
        compressed=AESGCM(bytes.fromhex((self.keys/(ref+'.key')).read_text())).decrypt(cipher[:12],cipher[12:],None)
        raw=zlib.decompress(compressed)
        if sha(raw)!=record['plain']:raise ValueError('Decoded object differs')
        self.used.add(ref)
        return raw

    def resume(self,record):
        ref=record['ref']
        if record['project']!=self.project or not re.fullmatch('[a-f0-9]{64}',ref):raise ValueError('Invalid upload')
        cipher=(self.keys/(ref+'.staged')).read_bytes()
        if sha(cipher)!=ref:raise ValueError('Staged object differs')
        key=bytes.fromhex((self.keys/(ref+'.key')).read_text())
        raw=zlib.decompress(AESGCM(key).decrypt(cipher[:12],cipher[12:],None))
        if sha(raw)!=record['plain']:raise ValueError('Staged plaintext differs')
        return self.put(raw)

    def put(self, raw, metadata=None):
        plain=sha(raw)
        for path in self.keys.glob('*.json'):
            if json.loads(path.read_bytes())['plain']==plain:
                self.read(path.stem)
                return path.stem
        intent=self.keys/(plain+'.upload')
        if intent.exists():
            record=json.loads(intent.read_bytes())
            ref=record['ref']
            if record['project']!=self.project or not re.fullmatch('[a-f0-9]{64}',ref):raise ValueError('Invalid upload intent')
        else:
            nonce=os.urandom(12);key=AESGCM.generate_key(bit_length=256)
            cipher=nonce+AESGCM(key).encrypt(nonce,zlib.compress(raw,3),None)
            if sum(p.stat().st_size for p in self.cloud.glob('*.enc'))+len(cipher)>self.limit:
                raise ValueError('Project encrypted object budget reached')
            ref=sha(cipher)
            with (self.keys/(ref+'.key')).open('x') as f:f.write(key.hex())
            (self.keys/(ref+'.key')).chmod(0o600)
            (self.keys/(ref+'.staged')).write_bytes(cipher)
            record=dict(project=self.project,plain=plain,size=len(cipher),ref=ref,**(metadata or {}))
            save(intent,record)
        staged=self.keys/(ref+'.staged');dest=self.cloud/(ref+'.enc')
        if digest(staged)!=ref:raise ValueError('Upload staging differs')
        with tempfile.TemporaryDirectory() as tmp:
            recalled=Path(tmp)/'recalled'
            if dest.exists() and dest.stat().st_size<record['size']:
                if dest.is_symlink() or not staged.read_bytes().startswith(dest.read_bytes()):raise ValueError('Conflicting upload')
                dest.unlink()  # An interrupted write belonging to this durable intent.
            if dest.exists():
                recall_uploaded(dest,recalled,ref)
            else:
                publish_and_recall(staged,dest,recalled,self.keys/(ref+'.key'))
            if sha(recalled.read_bytes())!=ref:raise ValueError('Cloud recall mismatch')
        save(self.keys/(ref+'.json'),record)
        intent.unlink();staged.unlink()
        self.new_bytes+=record['size'];self.used.add(ref)
        return ref

def expire_objects(project,cloud,keys,status,config,now=None):
    from lfp10_backup_status import backup_id
    storage=backup_id(project)
    keep=set();now=time.time() if now is None else now
    cutoff=now-30*86400
    with (status/'desktop'/(storage+'.lock')).open('a') as lock:
        fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
        sides={f.name.removesuffix('.objects.json'):f for f in keys.glob(storage+'-*.objects.json')}
        for receipt in keys.glob(storage+'-*.receipt.json'):
            if receipt.name.removesuffix('.receipt.json') not in sides:raise ValueError('Missing dependency record; retain all objects')
        for stem,path in sides.items():
            data=json.loads(path.read_bytes())
            if data['project']!=project:raise ValueError('Wrong dependency ownership')
            if (keys/(stem+'.receipt.json')).exists() or (keys/(stem+'.expiring.json')).exists() or path.stat().st_mtime>=cutoff:
                keep.update(data['objects'])
                continue
            # A point whose publication failed may have an archive but no verified receipt.
            archive=cloud/(stem+'.enc'); key=keys/(stem+'.key')
            if archive.exists():
                from lfp10_onedrive_backup import verify_ciphertext
                verify_ciphertext(archive,key)
                archive.unlink()
            key.unlink(missing_ok=True);path.unlink()
        obj=ProjectObjects(config)
        for path in [*obj.keys.glob('*.json'),*obj.keys.glob('*.upload')]:
            record=json.loads(path.read_bytes())
            ref=record['ref']
            if ref in keep or path.stat().st_mtime>=cutoff:continue
            if record['project']!=project or not re.fullmatch('[a-f0-9]{64}',ref):raise ValueError('Invalid object ownership')
            dest=obj.cloud/(ref+'.enc')
            if dest.exists():
                stage=obj.keys/(ref+'.staged')
                if dest.is_symlink() or (digest(dest)!=ref and not (path.suffix=='.upload' and stage.is_file() and digest(stage)==ref and stage.read_bytes().startswith(dest.read_bytes()))):
                    raise ValueError('Changed expired object')
                dest.unlink()
            (obj.keys/(ref+'.key')).unlink(missing_ok=True)
            (obj.keys/(ref+'.staged')).unlink(missing_ok=True)
            path.unlink()
