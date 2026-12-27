#!/usr/bin/env python3
"""Real Docker/PMRepo and compiled PM candidate suite; no real provider calls."""
from pathlib import Path
import argparse,os,subprocess,json,hashlib,datetime,shlex,sys
src=Path(__file__).resolve().parents[1];pm=src.parents[2]
p=argparse.ArgumentParser();p.add_argument('--fixture-root',type=Path,required=True);p.add_argument('--evidence-dir',type=Path,required=True);args=p.parse_args()
root=args.fixture_root.resolve();out=args.evidence_dir.resolve()
if not root.is_relative_to(pm/'runtime-loopforge-v2/lfp02') or not out.is_relative_to(pm/'reports/loopforge-v2/LFP-02'):raise SystemExit('Refusing non-package paths')
root.mkdir(exist_ok=False);out.mkdir(exist_ok=False)
env={k:os.environ[k] for k in ['HOME','USER','LOGNAME','LANG'] if k in os.environ};env.update(PATH='/usr/local/go/bin:/usr/local/bin:/usr/bin:/bin',GOCACHE=str(pm/'runtime-loopforge-v2/baseline/gocache'),GOMODCACHE=str(pm/'runtime-loopforge-v2/baseline/gomodcache'),GOTOOLCHAIN='go1.26.11',GOPROXY='off',GOMAXPROCS='4',TMPDIR='/tmp',LFP02_FIXTURE_ROOT=str(root),LFP02_EVIDENCE_DIR=str(out),LFP_TEST_MYSQL_DSN=(pm/'runtime-loopforge-v2/lfp01/private/test-dsn').read_text().strip())
required={'TestLFP02BoundaryCapabilities','TestLFP02Admission','TestLFP02NoLocalFallback','TestLFP02StopUnknown','TestLFP02RevokedGeneration','TestLFP02ConnectionExpiry','TestLFP02ToolDockerOperations','TestLFP02ToolDockerCompletedPoll','TestLFP02ToolDockerIsolation','TestLFP02ToolDockerStopTree','TestLFP02ToolDockerRevocation','TestLFP02ToolDockerControllerDeath','TestLFP02ToolDockerTimeoutAndForeignSession','TestLFP02ToolDockerPatchTraversal','TestLFP02NativeDynamic'}
required.update({'TestLFP02ApplicationLifecycle','TestLFP02ApplicationIsolation','TestLFP02ApplicationStopAndRecovery','TestLFP02ApplicationAuthorizationAndHandoff','TestLFP02ApplicationProviderTimeout','TestLFP02ApplicationRecoveryGuard','TestLFP02ApplicationMissingBoundary','TestLFP01Identity','TestLFP01HistoryGrant','TestLFP01AllEntrypoints','TestLFP01Revocation','TestLFP01CommentAndProposal','TestLFP01Connection','TestLFP01MutationTransaction','TestLFP01RetentionGuard'})
env['LFP02_PM_BINARY']=str(root/'meldloop-pm')
required.update({'TestLFP02ExecutionTurnCommitFailure','TestLFP02ApplicationJournalFailure','TestLFP02ApplicationStartJournalFailure','TestLFP02PasswordFallback','TestLFP02ToolWatchAuthorityBudget','TestLFP02NativeDiagnostics','TestLFP02ConfigMountTarget','TestLFP02SchemaInventory'})
required.update({'TestLFP02ToolStartupLifecycle','TestLFP02ToolTerminalAndEOF','TestLFP02ToolConcurrentContainment','TestLFP02ToolStartupUnknownDoesNotRetry','TestLFP02ToolDockerTransportFailures'})
# Observe CLI failures without changing arguments, interactive pipes or retrying.
wrapper=root/'docker-observed'
wrapper.write_text('#!/bin/sh\nexec '+shlex.quote(sys.executable)+' '+shlex.quote(str(src/'scripts/lfp02_observe_docker.py'))+' '+shlex.quote(str(out/'docker-commands.jsonl'))+' "$@"\n')
wrapper.chmod(0o700)
env['LFP02_DOCKER_BINARY']=str(wrapper)
commands=[]
def command(argv,log,timeout):
 started=datetime.datetime.now().astimezone().isoformat()
 with (out/log).open('w') as f:q=subprocess.run(argv,cwd=src,env=env,stdout=f,stderr=subprocess.STDOUT,timeout=timeout)
 commands.append({'argv':argv,'started_at':started,'exit':q.returncode,'log':log})
 (out/'commands.json').write_text(json.dumps(commands,indent=2)+'\n')
 return q
q=command([sys.executable,'scripts/lfp02_pipe_test.py'],'pipe-tests.log',30)
if q.returncode:raise SystemExit('Subprocess pipe diagnostics failed')
q=command(['go','build','-race','-o',env['LFP02_PM_BINARY'],'./cmd/loopforge-pm'],'build-service.log',240)
if q.returncode:raise SystemExit('PM service build failed')
packages=['./internal/authorization','./internal/repo','./internal/runtime','./internal/engine','./internal/httpapi']
q=subprocess.run(['go','test','-p=1','-list','^TestLFP0[12]']+packages,cwd=src,env=env,capture_output=True,text=True,timeout=180);(out/'test-list.log').write_text(q.stdout+q.stderr)
if q.returncode or not required<=set(q.stdout.splitlines()):raise SystemExit('Missing required test/build error')
# Each application lifecycle gets a fresh race-instrumented process.
# Legacy HTTP checks share one separate process to avoid repeated schema startup. This bounds the
# lifetime of native transports, TLS clients and race-detector history without
# omitting a test or changing any stop/quiet-window assertion.
logs=[];exit_codes=[]
q=command(['go','test','-race','-p=1','-json','-count=1','-timeout=600s']+packages[:-1]+['-run','^TestLFP0[12]'],'core-tests.jsonl',720)
logs.append('core-tests.jsonl');exit_codes.append(q.returncode)
q=subprocess.run(['go','test','-p=1','-list','^TestLFP0[12]','./internal/httpapi'],cwd=src,env=env,capture_output=True,text=True,timeout=180)
(out/'http-test-list.log').write_text(q.stdout+q.stderr)
if q.returncode:raise SystemExit('HTTP test discovery failed')
http_tests=[line for line in q.stdout.splitlines() if line.startswith('TestLFP0')]
groups=[([name],name) for name in http_tests if name.startswith('TestLFP02Application')]
legacy=[name for name in http_tests if not name.startswith('TestLFP02Application')]
groups.append((legacy,'http-legacy'))
for names,label in groups:
 log=label+'.jsonl';pattern='^('+ '|'.join(names) +')$'
 q=command(['go','test','-race','-p=1','-json','-count=1','-timeout=600s','./internal/httpapi','-run',pattern],log,720)
 logs.append(log);exit_codes.append(q.returncode)
(out/'tests.jsonl').write_text(''.join((out/log).read_text() for log in logs))
events=[json.loads(x) for x in (out/'tests.jsonl').read_text().splitlines() if x.startswith('{')];passed={x.get('Test') for x in events if x.get('Action')=='pass'};bad=[x for x in events if x.get('Action') in ('fail','skip')];ok=all(code==0 for code in exit_codes) and required<=passed and not bad
race_logs=[str(p.relative_to(out)) for p in out.rglob('*.log') if 'WARNING: DATA RACE' in p.read_text(errors='replace')]
ok=ok and not race_logs
files=subprocess.check_output(['git','ls-files','-z','--cached','--others','--exclude-standard'],cwd=src).decode().split('\0')
(out/'source-files.json').write_text(json.dumps({'head':subprocess.check_output(['git','rev-parse','HEAD'],cwd=src,text=True).strip(),'files':{f:hashlib.sha256((src/f).read_bytes()).hexdigest() for f in files if f and (src/f).is_file()}},indent=2)+'\n')
summary={'time':datetime.datetime.now().astimezone().isoformat(),'execution_window_validation':'pass' if ok else 'fail','required_passed':sorted(required&passed),'bad_events':bad,'race_logs':race_logs,'native_entry':'compiled PM authenticated HTTPS candidate with actual PMRepo and fixed Codex; public/default disabled','independent_review':'pending','real_model_calls':0,'provider':'deterministic local Responses substitute','binary_sha256':hashlib.sha256(Path(env['LFP02_PM_BINARY']).read_bytes()).hexdigest(),'reason':'success is execution-window candidate evidence, not independent review, real-account/model acceptance or public activation'}
(out/'summary.json').write_text(json.dumps(summary,indent=2)+'\n');print(json.dumps(summary));raise SystemExit(0 if ok else 1)
