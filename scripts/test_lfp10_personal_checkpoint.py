import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import time
import unittest
from unittest.mock import patch
from lfp10_backup_status import backup_id
from lfp10_project_objects import ProjectObjects,expire_objects,digest
from lfp10_tracked_worktree import state

class PersonalCheckpoint(unittest.TestCase):
    def setUp(self):
        self.tmp=tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup);self.root=Path(self.tmp.name)
        self.config=dict(project='one',object_cloud=str(self.root/'cloud/objects'),object_keys=str(self.root/'keys/objects'),object_budget_bytes=1<<20)
    def test_staged_addition_and_rename_keep_last_verified_point(self):
        from lfp10_backup_status import backup_attempt
        repo=self.root/'repo';linked=self.root/'linked';repo.mkdir()
        def git(*args,cwd=repo):subprocess.run(['git','-C',cwd,*args],capture_output=True,check=True)
        git('init');(repo/'original').write_text('content')
        git('add','.');git('-c','user.email=test@invalid','-c','user.name=Test','commit','-m','initial')
        git('worktree','add','-b','review',str(linked)); initial=state(linked)
        directory=self.root/'status';id=backup_id('one')
        from lfp10_backup_status import utcnow,DESKTOP_SCOPE
        with backup_attempt(directory,id) as confirm: good=confirm(utcnow(),snapshot_id='11111111-1111-4111-8111-111111111111',scope=DESKTOP_SCOPE)
        for rename in [False,True]:
            if rename:git('mv','original','renamed',cwd=linked)
            else:
                (linked/'added').write_text('pending');git('add','added',cwd=linked)
            with self.assertRaisesRegex(ValueError,'Staged Git changes'),backup_attempt(directory,id):
                state(linked)
            self.assertEqual(json.loads((directory/(id+'.json')).read_bytes())['last_verified'],good)
            git('reset','--hard','HEAD',cwd=linked)
        self.assertEqual(initial['tree'],state(linked)['tree'])
    def test_retry_reuses_ciphertext_and_retention_keeps_shared_object(self):
        def fail_after_write(src,dest,fetched,key):
            shutil.copyfile(src,dest)
            raise TimeoutError('injected missing remote confirmation')
        def recall(dest,output,expected):
            shutil.copyfile(dest,output);return digest(output)
        def upload(src,dest,fetched,key):
            shutil.copyfile(src,dest);return recall(dest,fetched,digest(src))
        s=ProjectObjects(self.config)
        with patch('lfp10_project_objects.publish_and_recall',fail_after_write),self.assertRaises(TimeoutError):s.put(b'v1')
        old_names=set(s.cloud.iterdir())
        with patch('lfp10_project_objects.publish_and_recall',side_effect=AssertionError),patch('lfp10_project_objects.recall_uploaded',recall):
            live=s.put(b'v1')
        self.assertEqual(old_names,set(s.cloud.iterdir()))
        with patch('lfp10_project_objects.publish_and_recall',upload):stale=s.put(b'v0')
        now=time.time();past=now-31*86400;storage=backup_id('one')
        keys=self.root/'keys';status=self.root/'status';(status/'desktop').mkdir(parents=True)
        for ref in [live,stale]:os.utime(s.keys/(ref+'.json'),(past,past))
        for suffix,refs in [('current',[live]),('previous',[live,stale])]:
            side=keys/(storage+'-'+suffix+'.objects.json');side.write_text(json.dumps(dict(project='one',objects=refs)));os.utime(side,(past,past))
        (keys/(storage+'-current.receipt.json')).write_text('{}')
        expire_objects('one',s.cloud.parent,keys,status,self.config,now)
        self.assertEqual(s.read(live),b'v1')
        self.assertFalse((s.cloud/(stale+'.enc')).exists())
        self.assertFalse((s.keys/(stale+'.key')).exists())
