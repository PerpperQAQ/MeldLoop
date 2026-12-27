#!/usr/bin/env python3
"""Real, dedicated MySQL+HTTPS acceptance; no provider/model client is used."""
import argparse
import base64
import datetime
import hashlib
import http.cookiejar
import json
import os
from pathlib import Path
import socket
import ssl
import subprocess
import time
import urllib.error
import urllib.request
import uuid

SOURCE = Path(__file__).resolve().parents[1]
PM = SOURCE.parents[2]
DOCKER = '/usr/local/bin/docker'
RESOURCE = 'ainative-lfv2-lfp01-mysql'
MYSQL = 'sha256:a81d043930e51745522bd5c430961cf8286f0a23f0a9a2a6e0108f7ea71b0902'
REQUIRED = {'TestLFP01Identity','TestLFP01HistoryGrant','TestLFP01AllEntrypoints','TestLFP01Revocation','TestLFP01CommentAndProposal','TestLFP01Connection','TestLFP01MutationTransaction','TestLFP01RetentionGuard'}


def redacted(value):
    if isinstance(value, dict):
        return {k: ('[REDACTED]' if k in {'csrf_token','token','assertion','credential_ref'} else redacted(v)) for k,v in value.items()}
    if isinstance(value,list):
        return [redacted(v) for v in value]
    return value


def main():
    parser=argparse.ArgumentParser()
    parser.add_argument('--runtime-root',type=Path,required=True)
    parser.add_argument('--evidence-dir',type=Path,required=True)
    parser.add_argument('--skip-tests',action='store_true',help='only when a separate current Go test run is recorded; never reports tests passed')
    parser.add_argument('--leave-running',action='store_true')
    args=parser.parse_args()
    root=args.runtime_root.resolve();out=args.evidence_dir.resolve()
    if root != (PM/'runtime-loopforge-v2/lfp01').resolve() or not out.is_relative_to(PM/'reports/loopforge-v2/LFP-01'):
        raise SystemExit('Refusing a runtime/evidence directory outside this package')
    out.mkdir(parents=True,exist_ok=False)
    private=root/'private/http-fixture';private.mkdir(parents=True,exist_ok=True);private.chmod(0o700)
    env={k:os.environ[k] for k in ('HOME','USER','LOGNAME','LANG') if k in os.environ}
    env.update(PATH=str(PM/'toolchains/node-v24.22.2-darwin-arm64/bin')+':/usr/local/go/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin',GOCACHE=str(PM/'runtime-loopforge-v2/baseline/gocache'),GOMODCACHE=str(PM/'runtime-loopforge-v2/baseline/gomodcache'),GOTOOLCHAIN='go1.26.11',GOPROXY='off',GOMAXPROCS='4')
    tmp=root/'tmp';tmp.mkdir(exist_ok=True)
    # Some upstream shell fixtures cannot tolerate a spaced TMPDIR.
    env['TMPDIR']='/tmp'
    commands=[];results=[];requests=[]
    def run(argv,name,timeout=180,input=None):
        start=datetime.datetime.now(datetime.timezone.utc).isoformat()
        with (out/(name+'.log')).open('w') as log:
            q=subprocess.run(argv,cwd=SOURCE,env=env,input=input,text=True,stdout=log,stderr=subprocess.STDOUT,timeout=timeout)
        commands.append({'argv':argv,'started_at':start,'exit':q.returncode,'log':name+'.log'})
        if q.returncode:raise RuntimeError(name+' failed; see bounded log')
        return (out/(name+'.log')).read_text()
    resource=json.loads(subprocess.check_output([DOCKER,'inspect',RESOURCE],text=True))[0]
    assert resource['Config']['Labels'].get('ainative.lfv2.package')=='LFP-01'
    assert resource['Image']==MYSQL and resource['State']['Running']
    assert resource['NetworkSettings']['Ports']['3306/tcp']==[{'HostIp':'127.0.0.1','HostPort':'19315'}]
    safe_resource={k:resource[k] for k in ['Id','Image','Mounts','NetworkSettings','State']}
    (out/'mysql-resource.json').write_text(json.dumps(safe_resource,indent=2)+'\n')
    run(['npm','--prefix','chatbot','run','lint'],'frontend-lint')
    run(['npm','--prefix','chatbot','test'],'frontend-tests',timeout=240)
    run(['npm','--prefix','chatbot','run','build'],'frontend-build',timeout=240)
    binary=root/'loopforge-pm';migrator=root/'loopforge-pm-migrate'
    run(['go','build','-o',str(binary),'./cmd/loopforge-pm'],'build-service')
    run(['go','build','-o',str(migrator),'./cmd/loopforge-pm-migrate'],'build-migrator')
    migration=SOURCE/'migrations/029_pm_identity.sql';migration_hash=hashlib.sha256(migration.read_bytes()).hexdigest()
    run([str(migrator),'--dsn-file',str(root/'private/api-dsn'),'--migration',str(migration),'--sha256',migration_hash],'migrate-api')
    run([str(migrator),'--dsn-file',str(root/'private/test-dsn'),'--migration',str(migration),'--sha256',migration_hash],'migrate-test')
    if not args.skip_tests:
        testenv=dict(env);testenv['LFP_TEST_MYSQL_DSN']=(root/'private/test-dsn').read_text().strip()
        started=time.time()
        with (out/'go-tests.jsonl').open('w') as log:
            q=subprocess.run(['go','test','-p=2','-json','-count=1','-timeout=180s','./internal/authorization','./internal/repo','./internal/httpapi','-run','^TestLFP01'],cwd=SOURCE,env=testenv,stdout=log,stderr=subprocess.STDOUT,timeout=240)
        events=[]
        for line in (out/'go-tests.jsonl').read_text().splitlines():
            try:events.append(json.loads(line))
            except ValueError:pass
        passed={e['Test'] for e in events if e.get('Test') and e.get('Action')=='pass'}
        failed=[e for e in events if e.get('Action') in ('fail','skip')]
        assert q.returncode==0 and REQUIRED<=passed and not failed,'required Go test failed, skipped, or missing'
        results.append({'case':'required_go_tests','passed':len(passed),'missing':sorted(REQUIRED-passed),'elapsed_seconds':time.time()-started,'status':'pass'})
    else:results.append({'case':'required_go_tests','status':'not_run_in_this_invocation'})
    key=private/'identity.key';pub=private/'identity.pub';cert=private/'tls.crt';tlskey=private/'tls.key';secret=private/'session-secret'
    if not key.exists():
        run(['openssl','genrsa','-out',str(key),'2048'],'create-fixture-identity')
    run(['openssl','rsa','-in',str(key),'-pubout','-out',str(pub)],'fixture-public-key')
    tls_config=private/'tls.cnf';tls_config.write_text('[req]\ndistinguished_name=dn\nx509_extensions=v3\nprompt=no\n[dn]\nCN=localhost\n[v3]\nsubjectAltName=DNS:localhost,IP:127.0.0.1\n')
    if not cert.exists():
        run(['openssl','req','-new','-x509','-newkey','rsa:2048','-nodes','-keyout',str(tlskey),'-out',str(cert),'-days','7','-config',str(tls_config)],'create-fixture-tls')
    if not secret.exists():secret.write_bytes(os.urandom(32))
    for f in private.iterdir():
        if f.is_file():f.chmod(0o600)
    port=19090;origin=f'https://127.0.0.1:{port}';issuer='https://lfp01.fixture.invalid';audience='lfp01-local-acceptance'
    def identity_hash(*parts):
        h=hashlib.sha256()
        for p in parts:
            b=p.encode();h.update(len(b).to_bytes(8,'big'));h.update(b)
        return h.hexdigest()
    config={'address':f'127.0.0.1:{port}','origin':origin,'issuer':issuer,'audience':audience,'key_id':'fixture','public_key_file':str(pub),'dsn_file':str(root/'private/api-dsn'),'session_secret_file':str(secret),'tls_cert_file':str(cert),'tls_key_file':str(tlskey),'credential_slots':{'A-slot':{'IdentityHash':identity_hash(issuer,'A'),'Reference':'fixture:connection-material-stays-in-trusted-controller'}}}
    configfile=private/'config.json';configfile.write_text(json.dumps(config,indent=2)+'\n');configfile.chmod(0o600)
    clean_config={k:v for k,v in config.items() if k not in {'credential_slots','dsn_file','session_secret_file','tls_key_file'}}
    (out/'config-public.json').write_text(json.dumps(clean_config,indent=2)+'\n')
    process=None;service_log=(out/'service.log').open('a');sslcontext=ssl._create_unverified_context()
    def start():
        nonlocal process
        with socket.socket() as sock:sock.bind(('127.0.0.1',port))
        process=subprocess.Popen([str(binary),'--config',str(configfile)],cwd=SOURCE,env=env,stdout=service_log,stderr=subprocess.STDOUT,start_new_session=True)
        deadline=time.monotonic()+30
        while time.monotonic()<deadline:
            if process.poll() is not None:raise RuntimeError('service exited during startup')
            try:
                with urllib.request.urlopen(origin+'/healthz',context=sslcontext,timeout=1) as response:
                    assert response.status==200
                    return
            except (OSError,urllib.error.URLError):time.sleep(.2)
        raise RuntimeError('service readiness timeout')
    def stop():
        nonlocal process
        if process is not None and process.poll() is None:
            process.terminate();process.wait(timeout=10)
    def token(actor):
        def b64(v):return base64.urlsafe_b64encode(v).decode().rstrip('=')
        h=b64(json.dumps({'alg':'RS256','kid':'fixture'},separators=(',',':')).encode());c=b64(json.dumps({'iss':issuer,'sub':actor,'aud':audience,'exp':int(time.time())+7200,'nbf':int(time.time())-1,'name':{'A':'创建者 A','B':'协作者 B','C':'成果查看者 C','M':'维护者 M'}[actor]},ensure_ascii=False,separators=(',',':')).encode());message=h+'.'+c
        signature=subprocess.check_output(['openssl','dgst','-sha256','-sign',str(key)],input=message.encode())
        return message+'.'+b64(signature)
    actors={}
    def call(actor,method,path,body=None,status=200,extra=None):
        a=actors.get(actor);headers={'Origin':origin,'Content-Type':'application/json'}
        if a:headers['X-CSRF-Token']=a['csrf']
        if method=='POST':headers['Idempotency-Key']=str(uuid.uuid4())
        headers.update(extra or {})
        request=urllib.request.Request(origin+'/api/pm/v1'+path,data=json.dumps(body).encode() if body is not None else None,method=method,headers=headers)
        opener=a['opener'] if a else urllib.request.build_opener(urllib.request.HTTPSHandler(context=sslcontext))
        try:response=opener.open(request,timeout=10)
        except urllib.error.HTTPError as e:response=e
        with response:code=response.status;data=json.load(response)
        requests.append({'actor':actor,'method':method,'path':path,'status':code,'response':redacted(data)})
        assert code==status,(method,path,code,status)
        return data.get('data')
    try:
        start()
        for actor in 'ABCM':
            jar=http.cookiejar.CookieJar();opener=urllib.request.build_opener(urllib.request.HTTPSHandler(context=sslcontext),urllib.request.HTTPCookieProcessor(jar))
            actors[actor]={'opener':opener,'jar':jar,'csrf':''}
            data=call(actor,'POST','/session',extra={'Authorization':'Bearer '+token(actor)})
            actors[actor].update(id=data['subject']['id'],csrf=data['csrf_token'])
        directory=call('A','GET','/projects')
        op=call('A','POST','/projects',{'name':'LFP-01 本地权限联验','expected_revision':directory['revision']});project=op['result_id'];revision=op['revision']
        marker='restart-'+str(uuid.uuid4())
        op=call('A','POST',f'/projects/{project}/issues',{'title':'接口与成果共享联验','output':marker,'expected_revision':revision});issue=op['result_id'];revision=op['revision']
        for actor in 'BC':
            op=call('A','POST','/grants',{'project_id':project,'subject_id':actors[actor]['id'],'resource':issue,'capability':'task.read','expected_revision':revision});revision=op['revision']
        for cap in ('project.read','task.create','member.manage'):
            op=call('A','POST','/grants',{'project_id':project,'subject_id':actors['M']['id'],'resource':project,'capability':cap,'expected_revision':revision});revision=op['revision']
        read=call('C','GET',f'/issues/{issue}');assert read['output']==marker
        call('C','GET',f'/issues/{issue}/history',status=403)
        call('M','GET',f'/issues/{issue}/history',status=403)
        me=call('A','GET','/me')
        connection=call('A','POST','/connections',{'project_id':project,'name':'本包受控测试连接','kind':'personal','credential_slot':'A-slot','expected_revision':me['connection_directory_revision']})
        revision=connection['revision']
        op=call('B','POST',f'/issues/{issue}/history-requests',{'expected_revision':revision,'acknowledge_full_history':True});revision=op['revision'];join=op['result_id']
        op=call('A','POST',f'/history-requests/{join}/decisions',{'expected_revision':revision,'decision':'approved'});revision=op['revision']
        call('B','GET',f'/issues/{issue}/history')
        results.append({'case':'independent_subject_http','actors':list(actors),'status':'pass'})
        first_pid=process.pid;stop();start();second_pid=process.pid
        recovered=call('C','GET',f'/issues/{issue}');assert recovered['output']==marker
        call('C','GET',f'/issues/{issue}/history',status=403)
        call('B','GET',f'/issues/{issue}/history')
        # Replay migration against populated synthetic data and prove no grants,
        # revisions or retained output are erased.
        run([str(migrator),'--dsn-file',str(root/'private/api-dsn'),'--migration',str(migration),'--sha256',migration_hash],'migrate-populated-replay')
        assert call('C','GET',f'/issues/{issue}')['output']==marker
        results.append({'case':'process_restart_and_migration_replay','first_pid':first_pid,'second_pid':second_pid,'marker_sha256':hashlib.sha256(marker.encode()).hexdigest(),'status':'pass'})
        fixture={'origin':origin,'issuer':issuer,'audience':audience,'project_id':project,'issue_id':issue,'connection_id':connection['result_id'],'identity_key_file':str(key),'config_file':str(configfile),'actors':{a:{'id':v['id']} for a,v in actors.items()},'server_pid':process.pid}
        (private/'fixture.json').write_text(json.dumps(fixture,ensure_ascii=False,indent=2)+'\n');(private/'fixture.json').chmod(0o600)
        public_fixture={k:v for k,v in fixture.items() if k not in {'identity_key_file','config_file'}}
        (out/'http-fixture-public.json').write_text(json.dumps(public_fixture,ensure_ascii=False,indent=2)+'\n')
        if args.leave_running:
            (root/'server-pid').write_text(str(process.pid)+'\n')
        else:stop()
    finally:
        if not args.leave_running:stop()
        service_log.close()
        (out/'http-requests-redacted.json').write_text(json.dumps(requests,ensure_ascii=False,indent=2)+'\n')
        (out/'commands.json').write_text(json.dumps(commands,ensure_ascii=False,indent=2)+'\n')
        (out/'results.json').write_text(json.dumps(results,ensure_ascii=False,indent=2)+'\n')
        tracked=subprocess.check_output(['git','ls-files','-z','--cached','--others','--exclude-standard'],cwd=SOURCE).decode().split('\0')
        hashes={p:hashlib.sha256((SOURCE/p).read_bytes()).hexdigest() for p in tracked if p and (SOURCE/p).is_file()}
        (out/'source-files.json').write_text(json.dumps({'head':subprocess.check_output(['git','rev-parse','HEAD'],cwd=SOURCE,text=True).strip(),'files':hashes},ensure_ascii=False,indent=2)+'\n')
    print(json.dumps({'status':'pass','results':results,'evidence':str(out),'service_left_running':args.leave_running},ensure_ascii=False))


if __name__=='__main__':main()
