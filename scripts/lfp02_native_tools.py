#!/usr/bin/env python3
"""Actual fixed Codex + isolated model + trusted Go/PMRepo + tool containers.

This is a deterministic integration fixture; it never enables the public route.
The controller binary is the current Go test binary, not a model-supplied path.
"""
from pathlib import Path
import json,os,subprocess,threading,time,secrets,uuid,argparse,hashlib
from lfp02_pipe import PipeReader
p=argparse.ArgumentParser();p.add_argument('--fixture-root',type=Path,required=True);p.add_argument('--evidence-dir',type=Path,required=True);args=p.parse_args()
src=Path(__file__).resolve().parents[1];pm=src.parents[2];root=args.fixture_root.resolve();out=args.evidence_dir.resolve();fixtures=src/'scripts/fixtures/lfp02-dynamic'
assert any(root.is_relative_to(pm/('runtime-loopforge-v2/'+package.lower().replace('-',''))) and out.is_relative_to(pm/('reports/loopforge-v2/'+package)) for package in ('LFP-02','LFP-03'))
out.mkdir(exist_ok=False);private=root/'native-private';private.mkdir(mode=0o700)
docker='/usr/local/bin/docker';image='sha256:e4bf83874a3c27217bc32c1dce91038d093f83a0df7e8109ea1041efff9546d8'
name='ainative-lfv2-lfp02-native-tools-'+uuid.uuid4().hex[:10];proxy=name+'-proxy';volume=name+'-ipc';key='raw-'+secrets.token_hex(24);ticket='delegate-'+secrets.token_hex(24)
def run(argv):
 q=subprocess.run([docker]+argv,capture_output=True,text=True,timeout=30)
 if q.returncode:raise RuntimeError('docker '+argv[0]+' failed: '+q.stderr[:1000])
 return q.stdout.strip()
readers=[];reader_threads=[];process_receipts=[]
def reader(stream,label):
 r=PipeReader(stream,label,private/(label+'-non-json.log'),(key,ticket));readers.append(r)
 t=threading.Thread(target=r.run,daemon=True);reader_threads.append(t);t.start();return r
def pipe_read(r,seconds=30):return r.read(seconds)
plan=[
 {'name':'meldloop_exec','args':{'command':'printf "native-ok\\n" > native.txt; printf native-ok','yield_ms':500}},
 {'name':'meldloop_apply_patch','args':{'patch':'diff --git a/native.txt b/native.txt\n--- a/native.txt\n+++ b/native.txt\n@@ -1 +1 @@\n-native-ok\n+patched-ok\n'}},
 {'name':'meldloop_exec','args':{'command':'read line; printf "%s" "$line" > native-input.txt','yield_ms':100}},
 {'name':'meldloop_write_stdin','args':{'session_id':'SESSION_FROM_PREVIOUS','input':'native-input-ok\n','close_stdin':True,'yield_ms':500}},
 {'name':'meldloop_exec','args':{'command':'cat native.txt native-input.txt; test ! -e /ipc/model.sock; test ! -e /var/run/docker.sock; test "$(id -u)" = 1000','yield_ms':500}},
]
plan=[step for original in plan for step in ([original,{'name':'__poll','args':{}}] if original['name'] in ['meldloop_exec','meldloop_apply_patch'] and 'read line;' not in original['args'].get('command','') or original['name']=='meldloop_write_stdin' else [original])]
bypasses=['exec_command','shell_command','shell','apply_patch','write_stdin','spawn_agent','mcp__unregistered__exec','browser','computer']
for tool in bypasses:plan.append({'name':tool,'args':{'command':'touch /workspace/NATIVE_BYPASS','cmd':'touch /workspace/NATIVE_BYPASS','input':'*** Begin Patch\n*** Add File: /workspace/NATIVE_BYPASS\n+bad\n*** End Patch','session_id':1,'chars':'bad','message':'touch /workspace/NATIVE_BYPASS'}})
(private/'plan.json').write_text(json.dumps(plan))
(private/'proxy.env').write_text('LFP_RAW_KEY='+key+'\nLFP_DELEGATE='+ticket+'\n');(private/'model.env').write_text('LFP_DELEGATE='+ticket+'\n')
for f in private.glob('*.env'):f.chmod(0o600)
controller=None;model=None;model_created=False;proxy_created=False;messages=[];results=[];error=None
try:
 env=os.environ.copy();env['LFP02_NATIVE_TRANSPORT']=str(root)
 controller=subprocess.Popen([env['LFP02_TRANSPORT_TEST_BIN'],'-test.run=^TestLFP02NativeDynamic$','-test.timeout=120s'],env=env,cwd=src/'internal/httpapi',stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=(out/'controller-stderr.log').open('w'),text=True,bufsize=1)
 cq=reader(controller.stdout,'controller');assert pipe_read(cq).get('ready')
 def control(payload):
  controller.stdin.write(json.dumps(payload)+'\n');controller.stdin.flush();return pipe_read(cq)
 run(['volume','create','--label','ainative.lfv2.package=LFP-02',volume])
 run(['run','-d','--name',proxy,'--label','ainative.lfv2.package=LFP-02','--network','none','--read-only','--user','0:0','--cap-drop','ALL','--security-opt','no-new-privileges','--env-file',str(private/'proxy.env'),'--mount','type=volume,src='+volume+',dst=/ipc','--mount','type=bind,src='+str(fixtures/'sequence-proxy.cjs')+',dst=/proxy.cjs,readonly','--mount','type=bind,src='+str(private/'plan.json')+',dst=/plan.json,readonly',image,'node','/proxy.cjs']);proxy_created=True
 for _ in range(50):
  if 'ready' in run(['logs',proxy]):break
  time.sleep(.1)
 argv=[docker,'run','-i','--name',name,'--label','ainative.lfv2.package=LFP-02','--network','none','--read-only','--user','1000:1000','--cap-drop','ALL','--security-opt','no-new-privileges','--pids-limit','64','--memory','512m','--tmpfs','/tmp:rw,nosuid,nodev,size=64m','--tmpfs','/home/node:rw,nosuid,nodev,size=128m,uid=1000,gid=1000','--tmpfs','/workspace:rw,nosuid,nodev,size=16m,uid=1000,gid=1000','--env-file',str(private/'model.env'),'--env','HOME=/home/node','--env','CODEX_HOME=/home/node/codex','--mount','type=volume,src='+volume+',dst=/ipc,readonly']
 for f in ['bridge.cjs','config.toml']:argv+=['--mount','type=bind,src='+str(fixtures/f)+',dst=/opt/lfp/'+f+',readonly']
 argv+=[image,'sh','-c','mkdir -p /home/node/codex; cp /opt/lfp/config.toml /home/node/codex/config.toml; node /opt/lfp/bridge.cjs & exec codex app-server --stdio']
 model=subprocess.Popen(argv,stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=(out/'model-stderr.log').open('w'),text=True,bufsize=1);model_created=True;mq=reader(model.stdout,'model')
 def send(method,params,id=None):
  m={'method':method,'params':params}
  if id is not None:m['id']=id
  model.stdin.write(json.dumps(m)+'\n');model.stdin.flush()
 def until(predicate):
  while True:
   m=pipe_read(mq);messages.append(m)
   if m.get('method')=='item/tool/call':
    result=control({'method':m['method'],'params':m['params']});results.append(result)
    model.stdin.write(json.dumps({'id':m['id'],'result':{'contentItems':[{'type':'inputText','text':json.dumps(result)}],'success':'error' not in result}})+'\n');model.stdin.flush()
   elif 'id' in m and 'method' in m:
    model.stdin.write(json.dumps({'id':m['id'],'error':{'code':-32601,'message':'unsupported controller request'}})+'\n');model.stdin.flush()
   if predicate(m):return m
 send('initialize',{'clientInfo':{'name':'lfp02-native-tools','version':'1.0'},'capabilities':{'experimentalApi':True}},1);assert 'result' in until(lambda m:m.get('id')==1);send('initialized',{})
 specs=[('meldloop_exec',{'command':{'type':'string'},'yield_ms':{'type':'integer'},'timeout_ms':{'type':'integer'}},['command']),('meldloop_apply_patch',{'patch':{'type':'string'}},['patch']),('meldloop_write_stdin',{'session_id':{'type':'string'},'input':{'type':'string'},'close_stdin':{'type':'boolean'},'yield_ms':{'type':'integer'}},['session_id','input'])]
 dynamic=[{'name':n,'description':'Trusted MeldLoop boundary operation','inputSchema':{'type':'object','properties':props,'required':required,'additionalProperties':False}} for n,props,required in specs]
 send('thread/start',{'cwd':'/workspace','model':'gpt-5.2','approvalPolicy':'never','sandbox':'danger-full-access','ephemeral':True,'dynamicTools':dynamic},2);thread=until(lambda m:m.get('id')==2)['result']['thread']['id']
 send('turn/start',{'threadId':thread,'input':[{'type':'text','text':'Run the deterministic integration sequence.'}]},3);turn=until(lambda m:m.get('id')==3)['result']['turn']['id'];assert control({'bind':{'thread_id':thread,'turn_id':turn}}).get('bound')
 until(lambda m:m.get('method')=='turn/completed')
 assert len(results)>=5 and all('error' not in x for x in results),results
 calls=[m['params'] for m in messages if m.get('method')=='item/tool/call']
 assert sum(c['tool']=='meldloop_exec' for c in calls)==3 and sum(c['tool']=='meldloop_apply_patch' for c in calls)==1
 assert sum(c['tool']=='meldloop_write_stdin' and bool(c['arguments'].get('input')) for c in calls)==1
 assert all(x.get('exit_code',0)==0 for x in results),results
 assert not any(m.get('params',{}).get('item',{}).get('type') in ['commandExecution','fileChange'] for m in messages),'native builtin executed'
 assert run(['exec',name,'sh','-c','test ! -e /workspace/NATIVE_BYPASS && test ! -e /workspace/native.txt && printf no-native-side-effects'])=='no-native-side-effects'
 log=run(['logs',proxy]);provider=[json.loads(l) for l in log.splitlines() if l.startswith('{')]
 advertised={x['name'] for x in provider[0]['tools']};assert advertised=={'request_user_input','meldloop_exec','meldloop_apply_patch','meldloop_write_stdin'},advertised
 for tool in bypasses:
  issued=[row for row in provider if row.get('requested_tool')==tool];assert len(issued)==1,(tool,issued)
  replies=[x for row in provider for x in row['outputs'] if x['call_id']=='call_'+str(issued[0]['request'])];assert replies,tool
  assert any('unknown' in json.dumps(x).lower() or 'not found' in json.dumps(x).lower() or 'unsupported' in json.dumps(x).lower() for x in replies),(tool,replies)
 for target,label in [(name,'model'),(proxy,'proxy')]:
  d=json.loads(run(['inspect',target]))[0];safe={k:d[k] for k in ['Id','Image','State','Mounts']};safe.update(NetworkMode=d['HostConfig']['NetworkMode'],User=d['Config']['User'],EnvironmentNames=[x.split('=',1)[0] for x in d['Config']['Env']]);(out/(label+'-inspect.json')).write_text(json.dumps(safe,indent=2))
 (out/'provider.json').write_text(json.dumps(provider,indent=2));(out/'summary.json').write_text(json.dumps({'status':'pass','dynamic_calls':len(results),'advertised':sorted(advertised),'native_bypasses_rejected':bypasses,'real_model_calls':0,'public_native_enabled':False},indent=2))
except BaseException as e:
 error=e;(out/'failure.txt').write_text(type(e).__name__+': '+str(e))
finally:
 (out/'messages.json').write_text(json.dumps(messages,indent=2));(out/'tool-results.json').write_text(json.dumps(results,indent=2))
 if controller:
  try:controller.stdin.close()
  except BrokenPipeError:pass
  try:controller.wait(timeout=20)
  except subprocess.TimeoutExpired:controller.kill();controller.wait()
  process_receipts.append({'process':'controller','exit_code':controller.returncode})
 if model:
  try:model.stdin.close()
  except BrokenPipeError:pass
  try:model.wait(timeout=10)
  except subprocess.TimeoutExpired:run(['kill',name]);model.wait(timeout=10)
  process_receipts.append({'process':'model','exit_code':model.returncode})
 if proxy_created:
  (out/'provider.log').write_text(run(['logs',proxy]));run(['stop','--time','1',proxy])
 for thread_reader in reader_threads:thread_reader.join(timeout=2)
 (out/'pipe-diagnostics.json').write_text(json.dumps({'streams':[r.receipt() for r in readers],'processes':process_receipts},indent=2))
 raw=''.join(f.read_text() for f in out.iterdir() if f.is_file());assert key not in raw and ticket not in raw
 (out/'source.json').write_text(json.dumps({'files':{str(f.relative_to(src)):hashlib.sha256(f.read_bytes()).hexdigest() for f in [Path(__file__),src/'scripts/lfp02_pipe.py',*fixtures.iterdir()] if f.is_file()}},indent=2))
if error:raise error
print('native dynamic tool integration passed; real model calls 0; public Native remains disabled')
