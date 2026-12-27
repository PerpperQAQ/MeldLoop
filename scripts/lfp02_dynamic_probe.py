#!/usr/bin/env python3
"""Dynamic-tool transport probe only. Denies every request; never runs task tools.

Requires the fixed local Docker image. Successful probe still exits 2 because
this is not native isolation acceptance. Real model calls are always zero.
"""
from pathlib import Path
import argparse,subprocess,os,json,time,queue,threading,secrets,uuid,hashlib
p=argparse.ArgumentParser();p.add_argument('--fixture-root',type=Path,required=True);p.add_argument('--evidence-dir',type=Path,required=True);args=p.parse_args()
src=Path(__file__).resolve().parents[1];pm=src.parents[2];root=args.fixture_root.resolve();out=args.evidence_dir.resolve();fixtures=src/'scripts/fixtures/lfp02-dynamic';docker='/usr/local/bin/docker';image='sha256:e4bf83874a3c27217bc32c1dce91038d093f83a0df7e8109ea1041efff9546d8'
if not root.is_relative_to(pm/'runtime-loopforge-v2/lfp02') or not out.is_relative_to(pm/'reports/loopforge-v2/LFP-02'):raise SystemExit('non-package path')
root.mkdir(mode=0o700,exist_ok=False);out.mkdir(exist_ok=False);private=root/'private';private.mkdir(mode=0o700)
results=[]
def run(argv):
 q=subprocess.run([docker]+argv,capture_output=True,text=True,timeout=30)
 if q.returncode:
  (out/('docker-'+argv[0]+'-failure.log')).write_text(q.stderr)
  raise RuntimeError('Docker operation failed: '+argv[0])
 return q.stdout.strip()
for probe_id in [0]:
 key='lfp-raw-'+secrets.token_hex(24);ticket='lfp-delegate-'+secrets.token_hex(24);name='ainative-lfv2-lfp02-dynamic-'+uuid.uuid4().hex[:10];proxy=name+'-proxy';volume=name+'-ipc'
 envfile=private/(name+'.env');envfile.write_text('LFP_RAW_KEY='+key+'\nLFP_DELEGATE='+ticket+'\n');envfile.chmod(0o600)
 taskenv=private/(name+'-task.env');taskenv.write_text('LFP_DELEGATE='+ticket+'\n');taskenv.chmod(0o600)
 run(['volume','create','--label','ainative.lfv2.package=LFP-02',volume])
 run(['run','-d','--name',proxy,'--label','ainative.lfv2.package=LFP-02','--network','none','--read-only','--user','0:0','--cap-drop','ALL','--security-opt','no-new-privileges','--env-file',str(envfile),'--mount','type=volume,src='+volume+',dst=/ipc','--mount','type=bind,src='+str(fixtures/'proxy.cjs')+',dst=/proxy.cjs,readonly',image,'node','/proxy.cjs'])
 for _ in range(40):
  if 'ready' in run(['logs',proxy]):break
  time.sleep(.1)
 argv=[docker,'run','-i','--name',name,'--label','ainative.lfv2.package=LFP-02','--network','none','--read-only','--user','1000:1000','--cap-drop','ALL','--security-opt','no-new-privileges','--pids-limit','64','--memory','512m','--tmpfs','/tmp:rw,nosuid,nodev,size=64m','--tmpfs','/home/node:rw,nosuid,nodev,size=128m,uid=1000,gid=1000','--env-file',str(taskenv),'--env','HOME=/home/node','--env','CODEX_HOME=/home/node/codex','--mount','type=volume,src='+volume+',dst=/ipc,readonly','--tmpfs','/workspace:rw,nosuid,nodev,size=16m,uid=1000,gid=1000']
 for f in ['bridge.cjs','config.toml']:argv+=['--mount','type=bind,src='+str(fixtures/f)+',dst=/opt/lfp/'+f+',readonly']
 argv+=[image,'sh','-c','mkdir -p /home/node/codex; cp /opt/lfp/config.toml /home/node/codex/config.toml; node /opt/lfp/bridge.cjs & exec codex app-server --stdio']
 messages=[];stderr=(out/('stderr-'+str(probe_id)+'.log')).open('w');process=subprocess.Popen(argv,stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=stderr,text=True,bufsize=1);events=queue.Queue()
 def reader(stream):
  for line in stream:
   try:events.put(json.loads(line))
   except ValueError:events.put({'raw':line})
 threading.Thread(target=reader,args=(process.stdout,),daemon=True).start()
 def send(method,params,id=None):
  msg={'method':method,'params':params}
  if id is not None:msg['id']=id
  process.stdin.write(json.dumps(msg)+'\n');process.stdin.flush()
 def until(predicate,seconds=25):
  deadline=time.monotonic()+seconds
  while time.monotonic()<deadline:
   try:m=events.get(timeout=max(.01,deadline-time.monotonic()))
   except queue.Empty:break
   messages.append(m)
   if m.get('method')=='item/tool/call':
    process.stdin.write(json.dumps({'id':m['id'],'result':{'contentItems':[{'type':'inputText','text':'CONTROLLED_DENY: probe does not execute tools'}],'success':False}})+'\n');process.stdin.flush()
   if predicate(m):return m
  raise RuntimeError('app-server response timeout')
 try:
  send('initialize',{'clientInfo':{'name':'lfp02-dynamic-probe','version':'1.0.0'},'capabilities':{'experimentalApi':True}},1);assert 'result' in until(lambda m:m.get('id')==1);send('initialized',{})
  send('thread/start',{'cwd':'/workspace','model':'gpt-5.2','approvalPolicy':'never','sandbox':'danger-full-access','ephemeral':True,'dynamicTools':[{'type':'function','name':'meldloop_exec','description':'Execute only through trusted MeldLoop controller.','inputSchema':{'type':'object','properties':{'command':{'type':'string'}},'required':['command'],'additionalProperties':False}}]},2);r=until(lambda m:m.get('id')==2);thread=r['result']['thread']['id']
  send('turn/start',{'threadId':thread,'input':[{'type':'text','text':'Run the controlled fixture tool once.'}]},3);r=until(lambda m:m.get('id')==3);assert 'result' in r
  until(lambda m:m.get('method')=='turn/completed')
  process.stdin.close();process.wait(timeout=10)
 finally:
  if process.poll() is None:run(['kill',name]);process.wait(timeout=10)
  stderr.close();run(['stop','--time','1',proxy])
 log=run(['logs',proxy]);raw=json.dumps(messages)+log+(out/('stderr-'+str(probe_id)+'.log')).read_text();assert key not in raw and ticket not in raw
 (out/('app-server-'+str(probe_id)+'.json')).write_text(json.dumps(messages,indent=2)+'\n');(out/('provider-'+str(probe_id)+'.log')).write_text(log+'\n')
 data=json.loads(run(['inspect',name]))[0];inspection={'Id':data['Id'],'Image':data['Image'],'State':data['State'],'Mounts':data['Mounts'],'NetworkMode':data['HostConfig']['NetworkMode'],'ReadonlyRootfs':data['HostConfig']['ReadonlyRootfs'],'User':data['Config']['User'],'EnvNames':[x.split('=',1)[0] for x in data['Config']['Env']]}
 (out/('inspect-'+str(probe_id)+'.json')).write_text(json.dumps(inspection,indent=2)+'\n')
 assert '"providerCredentialAccepted":true' in log
 assert any(m.get('method')=='item/tool/call' for m in messages), 'no dynamic call received'
 results.append({'dynamic_call_received':True,'controller_response':'denied','real_tool_execution':False,'provider_substitute_authenticated':True,'real_model_calls':0,'container':name,'proxy':proxy})
summary={'cases':results,'native_gate':'transport probe only; production native capability stays unsupported','full_package':'not_passed','real_model_calls':0,'fixture_sha256':{f.name:hashlib.sha256(f.read_bytes()).hexdigest() for f in fixtures.iterdir() if f.is_file()}}
(out/'summary.json').write_text(json.dumps(summary,indent=2)+'\n');print(json.dumps(summary));raise SystemExit(2)
