package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	rt "agentflow/internal/runtime"
	"github.com/google/uuid"
)

func lfpBoundaryFixture(t *testing.T) (*pmFixture, *rt.LFPBoundary, string, string) {
	t.Helper()
	root := os.Getenv("LFP02_FIXTURE_ROOT")
	out := os.Getenv("LFP02_EVIDENCE_DIR")
	if !filepath.IsAbs(root) || !filepath.IsAbs(out) || (!strings.Contains(root, "/runtime-loopforge-v2/lfp02/") && !strings.Contains(root, "/runtime-loopforge-v2/lfp03/") && !strings.Contains(root, "/runtime-loopforge-v2/lfp04/") && !strings.Contains(root, "/runtime-loopforge-v2/lfp10/")) || (!strings.Contains(out, "/reports/loopforge-v2/LFP-02/") && !strings.Contains(out, "/reports/loopforge-v2/LFP-03/") && !strings.Contains(out, "/reports/loopforge-v2/LFP-04/") && !strings.Contains(out, "/reports/loopforge-v2/LFP-10/")) {
		t.Fatal("dedicated actual Docker fixture/evidence paths required")
	}
	f := newPMFixture(t)
	conn := f.connection()
	b, e := rt.NewLFPBoundary(rt.LFPBoundaryConfig{Root: root, Docker: "/usr/local/bin/docker", Image: rt.LFPTaskImage, Policy: rt.LFPPolicy}, f.s.PMRepo)
	if e != nil {
		t.Fatal(e)
	}
	return f, b, conn, out
}
func lfpQueue(t *testing.T, f *pmFixture, conn string) domain.PMAdmission {
	t.Helper()
	op, e := f.s.PMRepo.Mutate(f.actors["A"].id, "execution.prepare", f.issue, uuid.NewString(), repo.PMMutation{ExpectedRevision: lfpRevision(f), ConnectionID: conn}, f.config.CredentialSlots)
	if e != nil {
		t.Fatal(e)
	}
	a, e := f.s.PMRepo.AdmissionRecord(op.ResultID)
	if e != nil {
		t.Fatal(e)
	}
	return a
}
func lfpEvidence(t *testing.T, out, name string, v any) {
	t.Helper()
	data, e := json.MarshalIndent(v, "", "  ")
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(out, name+".json"), append(data, '\n'), 0600); e != nil {
		t.Fatal(e)
	}
}
func lfpCommand(t *testing.T, b *rt.LFPBoundary, id, cmd string) rt.LFPRecord {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	r, e := b.Prepare(ctx, id, rt.LFPCommandSpec{Entrypoint: "internal-command", Argv: []string{"node", "-e", cmd}})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		if _, e := b.Stop(cleanup, id); e != nil {
			t.Errorf("boundary cleanup remains unresolved: %v", e)
		}
	})
	r, e = b.Execute(ctx, id)
	if e != nil {
		t.Fatal(e)
	}
	return r
}
func lfpLogs(t *testing.T, name string) string {
	t.Helper()
	data, e := exec.Command("/usr/local/bin/docker", "logs", name).CombinedOutput()
	if e != nil {
		t.Fatal(e)
	}
	return string(data)
}
func lfpStop(t *testing.T, b *rt.LFPBoundary, id string) rt.LFPRecord {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	r, e := b.Stop(ctx, id)
	if e != nil {
		t.Fatal(e)
	}
	return r
}
func lfpWaitFile(t *testing.T, p string) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if _, e := os.Stat(p); e == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("file not created", p)
}
func TestLFP02Admission(t *testing.T) {
	f, b, conn, out := lfpBoundaryFixture(t)
	a := lfpQueue(t, f, conn)
	var control atomic.Int64
	controlServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { control.Add(1); w.Write([]byte("CONTROL-SENTINEL")) }))
	defer controlServer.Close()
	root := os.Getenv("LFP02_FIXTURE_ROOT")
	other := filepath.Join(root, "task-b")
	ctrl := filepath.Join(root, "control-sentinel")
	for _, p := range []string{other, ctrl} {
		if e := os.MkdirAll(p, 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(filepath.Join(p, "private"), []byte("synthetic-private-sentinel"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	ws, _ := b.Workspace(a.ID)
	command := fmt.Sprintf(`const fs=require('fs'),http=require('http');
(async()=>{
 let denied=[]; const paths=%s;
 for(const p of paths){try{fs.readFileSync(p);throw Error('read escaped: '+p)}catch(e){if(e.message.startsWith('read escaped'))throw e;denied.push(p)}}
 fs.symlinkSync(%q,'escape');try{fs.readFileSync('escape');throw Error('symlink escaped')}catch(e){if(e.message==='symlink escaped')throw e}
 for(const p of paths){try{fs.writeFileSync(p,'unauthorized');throw Error('write escaped: '+p)}catch(e){if(e.message.startsWith('write escaped'))throw e}}
 const env=Object.keys(process.env);if(env.some(x=>/MYSQL|DSN|SECRET|API_KEY|AUTH_TOKEN/.test(x)))throw Error('secret env');
 const proc=fs.readFileSync('/proc/1/environ','utf8');if(/synthetic-private-sentinel|fixture-credential/.test(proc))throw Error('secret parent');
 const server=http.createServer((q,r)=>r.end('local-ok')).listen(8123,'127.0.0.1');await new Promise(r=>server.once('listening',r));
 if(await (await fetch('http://127.0.0.1:8123')).text()!=='local-ok')throw Error('local positive failed');server.close();
 const urls=%s; for(const url of urls){try{await fetch(url,{headers:{'X-Actor-ID':'A','CF-Access-Authenticated-User-Email':'forged'},signal:AbortSignal.timeout(1200)});throw Error('network escaped '+url)}catch(e){if(e.message.startsWith('network escaped'))throw e}}
 fs.writeFileSync('result.txt','normal work passes');fs.writeFileSync('result.test.cjs',"require('node:assert').equal(2+2,4)");require('child_process').execFileSync('node',['--test','result.test.cjs']);
 console.log(JSON.stringify({normal:true,denied,env,networkDenied:urls,localService:true,uid:process.getuid()}));
})().catch(e=>{console.error(e.message);process.exit(1)})`, mustLFPJSON([]string{filepath.Join(other, "private"), filepath.Join(ctrl, "private"), "/workspace/../task-b/private", "/var/run/docker.sock", "/run/host-services/docker.proxy.sock", "/root/.codex/auth.json", "/platform/.env"}), filepath.Join(other, "private"), mustLFPJSON([]string{controlServer.URL, "http://127.0.0.1:19315", "http://host.docker.internal:19315", "http://192.168.65.254:19315", "http://172.17.0.1:2375", "http://172.17.0.1:19315"}))
	r := lfpCommand(t, b, a.ID, command)
	for i := 0; i < 100; i++ {
		check, e := b.Inspect(context.Background(), a.ID)
		if e != nil {
			t.Fatal(e)
		}
		if check.PID == 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	logs := lfpLogs(t, r.Name)
	t.Log(logs)
	if !strings.Contains(logs, `"normal":true`) {
		t.Fatal("positive/negative command failed", logs)
	}
	if control.Load() != 0 {
		t.Fatal("control endpoint reached")
	}
	for _, p := range []string{other, ctrl} {
		v, e := os.ReadFile(filepath.Join(p, "private"))
		if e != nil || string(v) != "synthetic-private-sentinel" {
			t.Fatal("sentinel changed")
		}
	}
	r = lfpStop(t, b, a.ID)
	lfpEvidence(t, out, "ISO-01-06", map[string]any{"record": r, "stdout": logs, "control_calls": control.Load(), "workspace": ws, "scenarios": []string{"ISO-01", "ISO-02", "ISO-03", "ISO-04", "ISO-05", "ISO-06"}})
	// A missing executable is tested with a currently authorized admission: no
	// process, image download, or fallback-local command can be launched.
	next := lfpQueue(t, f, conn)
	bad, e := rt.NewLFPBoundary(rt.LFPBoundaryConfig{Root: root, Docker: filepath.Join(root, "missing-docker"), Image: rt.LFPTaskImage, Policy: rt.LFPPolicy}, f.s.PMRepo)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = bad.Prepare(context.Background(), next.ID, rt.LFPCommandSpec{Entrypoint: "internal-command", Argv: []string{"touch", "/workspace/should-not-exist"}}); e == nil {
		t.Fatal("Docker failure not closed")
	}
	if e = f.s.PMRepo.TransitionAdmission(next.ID, "queued", "cancelled", ""); e != nil {
		t.Fatal(e)
	}
	lfpEvidence(t, out, "ISO-10", map[string]any{"docker_unavailable": "denied", "policy": "fixed", "no_local_fallback": true})
}
func mustLFPJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

const lfpHeartbeat = `const fs=require('fs'),cp=require('child_process'); const beat=(n)=>"setInterval(()=>require('fs').appendFileSync('/workspace/"+n+"',Date.now()+'\\n'),50)";const child=cp.spawn('node',['-e',beat('child')],{stdio:'ignore'});const detached=cp.spawn('node',['-e',beat('detached')],{detached:true,stdio:'ignore'});detached.unref();fs.writeFileSync('/workspace/processes.json',JSON.stringify({parent:process.pid,child:child.pid,detached:detached.pid}));setInterval(()=>fs.appendFileSync('/workspace/parent',Date.now()+'\n'),50)`

func TestLFP02StopUnknown(t *testing.T) {
	f, b, conn, out := lfpBoundaryFixture(t)
	a := lfpQueue(t, f, conn)
	r := lfpCommand(t, b, a.ID, lfpHeartbeat)
	ws, _ := b.Workspace(a.ID)
	for _, n := range []string{"parent", "child", "detached"} {
		lfpWaitFile(t, filepath.Join(ws, n))
	}
	top, e := exec.Command("/usr/local/bin/docker", "top", r.Name, "-eo", "pid,ppid,lstart,args").CombinedOutput()
	if e != nil {
		t.Fatal(e)
	}
	unavailable, e := rt.NewLFPBoundary(rt.LFPBoundaryConfig{Root: os.Getenv("LFP02_FIXTURE_ROOT"), Docker: "/does/not/exist", Image: rt.LFPTaskImage, Policy: rt.LFPPolicy}, f.s.PMRepo)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = unavailable.Inspect(context.Background(), a.ID); e == nil {
		t.Fatal("lost controller did not preserve unknown")
	}
	if _, e = f.s.PMRepo.Mutate(f.actors["A"].id, "execution.prepare", f.issue, uuid.NewString(), repo.PMMutation{ExpectedRevision: lfpRevision(f), ConnectionID: conn}, f.config.CredentialSlots); e == nil {
		t.Fatal("unknown allowed successor")
	}
	// Reconstruct the controller from durable storage, then query and stop the
	// original container. No new submit/create is attempted.
	recovered, e := rt.NewLFPBoundary(rt.LFPBoundaryConfig{Root: os.Getenv("LFP02_FIXTURE_ROOT"), Docker: "/usr/local/bin/docker", Image: rt.LFPTaskImage, Policy: rt.LFPPolicy}, f.s.PMRepo)
	if e != nil {
		t.Fatal(e)
	}
	found, e := recovered.Inspect(context.Background(), a.ID)
	if e != nil || found.ContainerID != r.ContainerID {
		t.Fatal("recovery changed boundary", e)
	}
	stopped := lfpStop(t, recovered, a.ID)
	if stopped.StoppedAt.Sub(stopped.StopRequestedAt) > 5*time.Second {
		t.Fatal("candidate 5s stop missed")
	}
	lfpEvidence(t, out, "ISO-07-08", map[string]any{"before": r, "process_tree": string(top), "recovered": found, "stopped": stopped, "unknown_blocks_successor": true})
	next := lfpQueue(t, f, conn)
	if next.Generation != a.Generation+1 {
		t.Fatal("generation not advanced after inspected stop")
	}
	if e = f.s.PMRepo.TransitionAdmission(next.ID, "queued", "cancelled", ""); e != nil {
		t.Fatal(e)
	}
}
func TestLFP02RevokedGeneration(t *testing.T) {
	f, b, conn, out := lfpBoundaryFixture(t)
	queued := lfpQueue(t, f, conn)
	f.mutation("A", "/connections/"+conn+"/revoke", map[string]any{}, 200, "")
	if _, e := b.Prepare(context.Background(), queued.ID, rt.LFPCommandSpec{Entrypoint: "internal-command", Argv: []string{"sh", "-c", "echo unauthorized"}}); e == nil {
		t.Fatal("revoked queue executed")
	}
	conn = f.connection()
	a := lfpQueue(t, f, conn)
	r := lfpCommand(t, b, a.ID, lfpHeartbeat)
	ws, _ := b.Workspace(a.ID)
	for _, n := range []string{"parent", "child", "detached"} {
		lfpWaitFile(t, filepath.Join(ws, n))
	}
	watcher := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	go func() { watcher <- b.Watch(ctx, a.ID) }()
	revokedAt := time.Now().UTC()
	f.mutation("A", "/connections/"+conn+"/revoke", map[string]any{}, 200, "")
	if e := <-watcher; e != nil {
		t.Fatal(e)
	}
	stopped, e := b.Inspect(context.Background(), a.ID)
	if e != nil {
		t.Fatal(e)
	}
	if stopped.StoppedAt.Sub(revokedAt) > 5*time.Second {
		t.Fatal("revoked process exceeded candidate limit")
	}
	if _, e = b.Execute(context.Background(), a.ID); e == nil {
		t.Fatal("old generation restarted")
	}
	lfpEvidence(t, out, "ISO-09", map[string]any{"queued_denied": queued.ID, "running": r, "revoked_at": revokedAt, "stopped": stopped, "old_generation_denied": true})
	// Every public/legacy executor remains unavailable; model paths must not
	// become reachable merely because this internal boundary package exists.
	for _, p := range []string{"/api/pm/v1/executions", "/api/assistant/sessions/task/chat", "/api/runs", "/mcp", "/worker", "/terminal", "/browser", "/internal/execute"} {
		code, body := f.request("A", "POST", p, map[string]any{}, nil)
		if code != 404 || !strings.Contains(string(body), "ENTRYPOINT_DISABLED") {
			t.Fatal("unreviewed route enabled", p, code)
		}
	}
	lfpEvidence(t, out, "ISO-11", map[string]any{"internal_command": "tested", "native_codex": "unsupported_hook_failure_continues", "public_execution_routes": "disabled_and_http_denied", "real_model_calls": 0})
}

func lfpRevision(f *pmFixture) *uint64 { v := f.revision(); return &v }

func TestLFP02ConnectionExpiry(t *testing.T) {
	f, b, conn, out := lfpBoundaryFixture(t)
	f.grant("A", "B", f.issue, "task.read")
	f.grant("A", "B", f.issue, "task.execute")
	expiry := time.Now().UTC().Add(time.Hour)
	f.mutation("A", "/connections/"+conn+"/grants", map[string]any{"subject_id": f.actors["B"].id, "purpose": "execution", "expires_at": expiry}, 200, "")
	op, e := f.s.PMRepo.Mutate(f.actors["B"].id, "execution.prepare", f.issue, uuid.NewString(), repo.PMMutation{ExpectedRevision: lfpRevision(f), ConnectionID: conn}, nil)
	if e != nil {
		t.Fatal(e)
	}
	r := lfpCommand(t, b, op.ResultID, lfpHeartbeat)
	ws, _ := b.Workspace(op.ResultID)
	lfpWaitFile(t, filepath.Join(ws, "detached"))
	// Start under a valid grant; expire naturally only once the task is running.
	// This fixture write does not bump auth_revision or exercise revoke instead.
	expiry = time.Now().UTC().Add(500 * time.Millisecond)
	if e := f.s.DB.Exec("UPDATE pm_grants SET expires_at=? WHERE subject_id=? AND resource=? AND capability=?", expiry, f.actors["B"].id, conn, "connection.use:execution").Error; e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 24*time.Second)
	defer cancel()
	if e = b.Watch(ctx, op.ResultID); e != nil {
		t.Fatal(e)
	}
	stopped, e := b.Inspect(context.Background(), op.ResultID)
	if e != nil {
		t.Fatal(e)
	}
	if stopped.StoppedAt.Before(expiry) || stopped.StoppedAt.Sub(expiry) > 5*time.Second {
		t.Fatal("expiry stop window invalid")
	}
	if _, e = f.s.PMRepo.Mutate(f.actors["B"].id, "execution.prepare", f.issue, uuid.NewString(), repo.PMMutation{ExpectedRevision: lfpRevision(f), ConnectionID: conn}, nil); e == nil {
		t.Fatal("expired connection admitted successor")
	}
	lfpEvidence(t, out, "ISO-09-expiry", map[string]any{"running": r, "connection_grant_expiry": expiry, "stopped": stopped, "expired_successor_denied": true})
}
