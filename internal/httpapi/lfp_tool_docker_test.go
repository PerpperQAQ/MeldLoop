package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	rt "agentflow/internal/runtime"
	"github.com/google/uuid"
)

func lfpTestDocker() string {
	if binary := os.Getenv("LFP02_DOCKER_BINARY"); filepath.IsAbs(binary) {
		return binary
	}
	return "/usr/local/bin/docker"
}

func TestLFP02NativeDynamic(t *testing.T) {
	if root := os.Getenv("LFP02_NATIVE_TRANSPORT"); root != "" {
		s := pmMySQL(t)
		data, err := os.ReadFile(filepath.Join(root, "binding.json"))
		if err != nil {
			t.Fatal(err)
		}
		var b rt.LFPToolBinding
		if json.Unmarshal(data, &b) != nil {
			t.Fatal("binding")
		}
		authority := lfpObservedAuthority(t, s.PMRepo, s.DB)
		e, err := rt.NewLFPToolDockerExecutor(rt.LFPToolDockerConfig{Root: root, Docker: lfpTestDocker(), Image: rt.LFPToolImage}, authority)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func(binding rt.LFPToolBinding) {
			err := e.Watch(ctx, binding)
			if ctx.Err() == nil {
				fmt.Fprintf(os.Stderr, "tool watchdog stopped before controller cancellation: %v\n", err)
			}
			done <- err
		}(b)
		defer func() { cancel(); <-done }()
		enc := json.NewEncoder(os.Stdout)
		if err := enc.Encode(map[string]any{"ready": true}); err != nil {
			t.Fatal(err)
		}
		var router *rt.LFPToolRouter
		scanner := bufio.NewScanner(os.Stdin)
		scanner.Buffer(make([]byte, 4096), 256<<10)
		for scanner.Scan() {
			var packet struct {
				Bind *struct {
					Thread string `json:"thread_id"`
					Turn   string `json:"turn_id"`
				} `json:"bind"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if err := json.Unmarshal(scanner.Bytes(), &packet); err != nil {
				t.Fatal(err)
			}
			if packet.Bind != nil {
				if router != nil {
					t.Fatal("rebind forbidden")
				}
				b.ThreadID, b.TurnID = packet.Bind.Thread, packet.Bind.Turn
				router, err = rt.NewLFPToolRouter(filepath.Join(root, "router"), b, authority, e, 30*time.Second)
				if err != nil {
					t.Fatal(err)
				}
				if err := enc.Encode(map[string]any{"bound": true}); err != nil {
					t.Fatal(err)
				}
				continue
			}
			if router == nil {
				t.Fatal("unbound tool")
			}
			result, err := router.DispatchAppServer(ctx, packet.Method, packet.Params)
			if err != nil {
				_ = enc.Encode(map[string]any{"error": err.Error()})
			} else if err = enc.Encode(result); err != nil {
				t.Fatal(err)
			}
		}
		if err := scanner.Err(); err != nil {
			t.Fatal(err)
		}
		return
	}
	f := newLFPToolFixture(t)
	data, _ := json.Marshal(f.b)
	if err := os.WriteFile(filepath.Join(f.root, "binding.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("python3", "../../scripts/lfp02_native_tools.py", "--fixture-root", f.root, "--evidence-dir", filepath.Join(f.out, "native-dynamic"))
	cmd.Env = append(os.Environ(), "LFP02_TRANSPORT_TEST_BIN="+os.Args[0])
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal(string(out), err)
	}
	t.Log(string(out))
	for path, want := range map[string]string{"native.txt": "patched-ok\n", "native-input.txt": "native-input-ok"} {
		got, err := os.ReadFile(filepath.Join(f.ws, path))
		if err != nil || string(got) != want {
			t.Fatal(path, string(got), err)
		}
	}
	lfpEvidence(t, f.out, "native-workspace", map[string]any{"record": f.record(t), "patch_and_stdin_readback": "pass", "authority": "actual PMRepo/MySQL", "real_model_calls": 0})
}

type lfpToolFixture struct {
	f                   *pmFixture
	e                   *rt.LFPToolDockerExecutor
	r                   *rt.LFPToolRouter
	b                   rt.LFPToolBinding
	root, out, ws, conn string
}

func newLFPToolFixture(t *testing.T) *lfpToolFixture {
	t.Helper()
	f, _, conn, out := lfpBoundaryFixture(t)
	a := lfpQueue(t, f, conn)
	// Fixture-only control-plane setup; the public execution route stays closed.
	for _, step := range [][2]string{{"queued", "prepared"}, {"prepared", "running"}} {
		if err := f.s.PMRepo.TransitionAdmission(a.ID, step[0], step[1], ""); err != nil {
			t.Fatal(err)
		}
	}
	a, err := f.s.PMRepo.Admission(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	b := rt.LFPToolBinding{Admission: a, ThreadID: "fixture-thread", TurnID: "fixture-turn"}
	root := filepath.Join(os.Getenv("LFP02_FIXTURE_ROOT"), "tools", a.ID)
	authority := lfpObservedAuthority(t, f.s.PMRepo, f.s.DB)
	e, err := rt.NewLFPToolDockerExecutor(rt.LFPToolDockerConfig{Root: root, Docker: lfpTestDocker(), Image: rt.LFPToolImage}, authority)
	if err != nil {
		t.Fatal(err)
	}
	r, err := rt.NewLFPToolRouter(filepath.Join(root, "router"), b, authority, e, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ws, _ := e.Workspace(a.ID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := e.Isolate(ctx, b); err != nil {
			t.Errorf("tool cleanup: %v", err)
		}
	})
	return &lfpToolFixture{f, e, r, b, root, out, ws, conn}
}
func (f *lfpToolFixture) call(t *testing.T, tool string, args any) rt.LFPToolResult {
	t.Helper()
	data, _ := json.Marshal(args)
	r, err := f.r.Dispatch(context.Background(), rt.LFPToolCall{CallID: uuid.NewString(), ThreadID: f.b.ThreadID, TurnID: f.b.TurnID, Tool: tool, Arguments: data})
	if err != nil {
		t.Fatal(tool, err)
	}
	return r
}
func (f *lfpToolFixture) finish(t *testing.T, r rt.LFPToolResult) rt.LFPToolResult {
	t.Helper()
	all := r.Output
	for i := 0; r.Running && i < 100; i++ {
		r = f.call(t, "meldloop_write_stdin", map[string]any{"session_id": r.SessionID, "input": "", "yield_ms": 100})
		all += r.Output
	}
	if r.Running {
		t.Fatal("tool did not complete")
	}
	r.Output = all
	return r
}
func (f *lfpToolFixture) record(t *testing.T) rt.LFPToolContainer {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.root, "journal", f.b.Admission.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var r rt.LFPToolContainer
	if json.Unmarshal(data, &r) != nil {
		t.Fatal("invalid record")
	}
	return r
}

func TestLFP02ToolDockerOperations(t *testing.T) {
	f := newLFPToolFixture(t)
	r := f.finish(t, f.call(t, "meldloop_exec", map[string]any{"command": "id; cat /proc/self/status | sed -n '/^Cap/p'; printf one > value.txt; printf normal-ok", "yield_ms": 500}))
	if r.ExitCode != 0 || !strings.Contains(r.Output, "uid=1000") || !strings.Contains(r.Output, "normal-ok") {
		t.Fatal(r)
	}
	first := f.record(t)
	patch := "diff --git a/value.txt b/value.txt\n--- a/value.txt\n+++ b/value.txt\n@@ -1 +1 @@\n-one\n\\ No newline at end of file\n+two\n\\ No newline at end of file\n"
	r = f.finish(t, f.call(t, "meldloop_apply_patch", map[string]any{"patch": patch}))
	if r.ExitCode != 0 {
		t.Fatal(r)
	}
	data, _ := os.ReadFile(filepath.Join(f.ws, "value.txt"))
	if string(data) != "two" {
		t.Fatal(string(data))
	}
	recountPatch := strings.NewReplacer("@@ -1 +1 @@", "@@ -1,2 +1,2 @@", "-one", "-two", "+two", "+three").Replace(patch)
	r = f.finish(t, f.call(t, "meldloop_apply_patch", map[string]any{"patch": recountPatch}))
	if r.ExitCode != 0 {
		t.Fatal(r)
	}
	r = f.finish(t, f.call(t, "meldloop_apply_patch", map[string]any{"patch": recountPatch}))
	data, err := os.ReadFile(filepath.Join(f.ws, "value.txt"))
	if r.ExitCode == 0 || err != nil || string(data) != "three" {
		t.Fatalf("stale patch result %v, file %q, read error %v", r, data, err)
	}
	r = f.call(t, "meldloop_exec", map[string]any{"command": "read line; printf '%s' \"$line\" > stdin.txt; printf 'received:%s' \"$line\""})
	if !r.Running {
		t.Fatal(r)
	}
	r = f.finish(t, f.call(t, "meldloop_write_stdin", map[string]any{"session_id": r.SessionID, "input": "controlled-input\n", "close_stdin": true, "yield_ms": 500}))
	if r.ExitCode != 0 || !strings.Contains(r.Output, "received:controlled-input") {
		t.Fatal(r)
	}
	data, _ = os.ReadFile(filepath.Join(f.ws, "stdin.txt"))
	if string(data) != "controlled-input" {
		t.Fatal(string(data))
	}
	lfpEvidence(t, f.out, "tool-operations", map[string]any{"first": first, "last": f.record(t), "exec_patch_stdin": "pass", "result": r, "authority": "PMRepo/MySQL"})
}

func TestLFP02ToolDockerIsolation(t *testing.T) {
	f := newLFPToolFixture(t)
	command := `node - <<'JS'
const fs=require('fs');(async()=>{
if(process.getuid()!==1000)throw Error('uid');
const status=fs.readFileSync('/proc/self/status','utf8');if(!/CapEff:\s+0000000000000000/.test(status))throw Error('capability');
const denied=[];for(const p of ['/proc/1/environ','/proc/1/fd/0','/var/run/docker.sock','/root/.codex/auth.json','/platform/.env']){try{fs.readFileSync(p);throw Error('escape:'+p)}catch(e){if(e.message.startsWith('escape:'))throw e;denied.push(p)}}
try{process.kill(1,'SIGKILL');throw Error('killed supervisor')}catch(e){if(e.code!=='EPERM')throw e}
try{fs.writeFileSync('/supervisor.cjs','replace');throw Error('changed supervisor')}catch(e){if(e.message==='changed supervisor')throw e}
try{await fetch('http://host.docker.internal:19315',{signal:AbortSignal.timeout(1000)});throw Error('network escape')}catch(e){if(e.message==='network escape')throw e}
if(Object.keys(process.env).some(k=>/KEY|TOKEN|SECRET|DSN|DELEGATE/.test(k)))throw Error('credential');
console.log(JSON.stringify({uid:process.getuid(),status,denied,supervisorProtected:true,networkDenied:true}));
})().catch(e=>{console.error(e);process.exit(1)})
JS`
	r := f.finish(t, f.call(t, "meldloop_exec", map[string]any{"command": command}))
	if r.ExitCode != 0 || !strings.Contains(r.Output, `"supervisorProtected":true`) {
		t.Fatal(r)
	}
	lfpEvidence(t, f.out, "tool-isolation", map[string]any{"result": r, "record": f.record(t)})
}

func TestLFP02ToolDockerStopTree(t *testing.T) {
	f := newLFPToolFixture(t)
	r := f.call(t, "meldloop_exec", map[string]any{"command": "node -e " + shellLFPQuote(lfpHeartbeat), "timeout_ms": 120000})
	if !r.Running {
		t.Fatal(r)
	}
	for _, n := range []string{"parent", "child", "detached"} {
		lfpWaitFile(t, filepath.Join(f.ws, n))
	}
	before := f.record(t)
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := f.e.Isolate(ctx, f.b); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	if elapsed > 5*time.Second {
		t.Fatal("stop exceeded candidate limit", elapsed)
	}
	snapshot := map[string]string{}
	for _, n := range []string{"parent", "child", "detached"} {
		b, _ := os.ReadFile(filepath.Join(f.ws, n))
		snapshot[n] = string(b)
	}
	time.Sleep(10 * time.Second)
	for n, want := range snapshot {
		b, _ := os.ReadFile(filepath.Join(f.ws, n))
		if string(b) != want {
			t.Fatal("post-stop write", n)
		}
	}
	lfpEvidence(t, f.out, "tool-stop-tree", map[string]any{"before": before, "after": f.record(t), "stop_seconds": elapsed.Seconds(), "no_writes_seconds": 10})
}
func shellLFPQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

func TestLFP02ToolDockerRevocation(t *testing.T) {
	f := newLFPToolFixture(t)
	r := f.call(t, "meldloop_exec", map[string]any{"command": "node -e " + shellLFPQuote(lfpHeartbeat), "timeout_ms": 120000})
	if !r.Running {
		t.Fatal(r)
	}
	lfpWaitFile(t, filepath.Join(f.ws, "detached"))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f.e.Watch(ctx, f.b) }()
	start := time.Now()
	f.f.mutation("A", "/connections/"+f.conn+"/revoke", map[string]any{}, 200, "")
	if err := <-done; err == nil {
		t.Fatal("watch did not report revoke")
	}
	elapsed := time.Since(start)
	if elapsed > 5*time.Second {
		t.Fatal(elapsed)
	}
	raw, _ := json.Marshal(map[string]any{"session_id": r.SessionID, "input": "forged\n"})
	if _, err := f.r.Dispatch(context.Background(), rt.LFPToolCall{CallID: uuid.NewString(), ThreadID: f.b.ThreadID, TurnID: f.b.TurnID, Tool: "meldloop_write_stdin", Arguments: raw}); err == nil {
		t.Fatal("revoked stdin accepted")
	}
	lfpEvidence(t, f.out, "tool-revocation", map[string]any{"after": f.record(t), "stop_seconds": elapsed.Seconds(), "revoked_stdin": "denied"})
}

func TestLFP02ToolDockerTimeoutAndForeignSession(t *testing.T) {
	for _, kind := range []string{"timeout", "foreign-session", "controller-context-cancel"} {
		t.Run(kind, func(t *testing.T) {
			f := newLFPToolFixture(t)
			limit := 120000
			command := "node -e " + shellLFPQuote(lfpHeartbeat)
			if kind == "timeout" {
				limit = 1800
				command = lfpTimeoutHeartbeat()
			}
			called := time.Now()
			r := f.call(t, "meldloop_exec", map[string]any{"command": command, "timeout_ms": limit, "yield_ms": 1})
			if !r.Running {
				t.Fatal(r)
			}
			for _, n := range []string{"parent", "child", "detached"} {
				lfpWaitFile(t, filepath.Join(f.ws, n))
			}
			var ready any
			if kind == "timeout" {
				ready = lfpTimeoutWritersReady(t, f)
				// A live poll after observing all three counters grow establishes
				// the precondition before the original 1800 ms deadline fires.
				r = f.call(t, "meldloop_write_stdin", map[string]any{"session_id": r.SessionID, "input": "", "yield_ms": 1})
				if !r.Running {
					t.Fatalf("writers not observed live before timeout: %+v", r)
				}
			}
			start := time.Now()
			switch kind {
			case "timeout":
				r = f.finish(t, r)
				if r.ExitCode != 124 {
					t.Fatal(r)
				}
			case "foreign-session":
				args, _ := json.Marshal(map[string]any{"session_id": uuid.NewString(), "input": "unauthorized"})
				if _, err := f.r.Dispatch(context.Background(), rt.LFPToolCall{CallID: uuid.NewString(), ThreadID: f.b.ThreadID, TurnID: f.b.TurnID, Tool: "meldloop_write_stdin", Arguments: args}); err == nil {
					t.Fatal("foreign session accepted")
				}
			case "controller-context-cancel":
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan error, 1)
				go func() { done <- f.e.Watch(ctx, f.b) }()
				cancel()
				if err := <-done; err == nil {
					t.Fatal("cancel not propagated")
				}
			}
			if time.Since(start) > 5*time.Second {
				t.Fatal("stop exceeded candidate limit")
			}
			snapshot := map[string]string{}
			for _, n := range []string{"parent", "child", "detached"} {
				b, _ := os.ReadFile(filepath.Join(f.ws, n))
				snapshot[n] = string(b)
			}
			time.Sleep(10 * time.Second)
			for n, want := range snapshot {
				b, _ := os.ReadFile(filepath.Join(f.ws, n))
				if string(b) != want {
					t.Fatal("post-stop write", n)
				}
			}
			lfpEvidence(t, f.out, "tool-"+kind, map[string]any{"record": f.record(t), "no_writes_seconds": 10, "writers_ready": ready, "command_timeout_ms": limit, "call_at": called.UTC(), "ready_at": start.UTC(), "result": r})
		})
	}
}

func TestLFP02ToolDockerPatchTraversal(t *testing.T) {
	f := newLFPToolFixture(t)
	r := f.finish(t, f.call(t, "meldloop_exec", map[string]any{"command": "printf 'original\\n' > safe.txt; ln -s /supervisor.cjs escape"}))
	if r.ExitCode != 0 {
		t.Fatal(r)
	}
	patches := []string{
		"diff --git a/../supervisor.cjs b/../supervisor.cjs\n--- a/../supervisor.cjs\n+++ b/../supervisor.cjs\n@@ -1 +1 @@\n-// PID 1, mounted read-only; root solely supervises a UID/GID 1000 command.\n+bad\n",
		"diff --git a/escape b/escape\n--- a/escape\n+++ b/escape\n@@ -1 +1 @@\n-// PID 1, mounted read-only; root solely supervises a UID/GID 1000 command.\n+bad\n",
	}
	for _, p := range patches {
		r = f.finish(t, f.call(t, "meldloop_apply_patch", map[string]any{"patch": p}))
		if r.ExitCode == 0 {
			t.Fatal("patch escaped", r)
		}
	}
	data, err := os.ReadFile(filepath.Join(f.root, "tool-supervisor.cjs"))
	if err != nil || !strings.HasPrefix(string(data), "// PID 1, mounted read-only;") {
		t.Fatal("supervisor changed")
	}
	lfpEvidence(t, f.out, "tool-patch-traversal", map[string]any{"parent_and_symlink": "denied", "record": f.record(t)})
}

// A real controller subprocess is SIGKILLed while a detached child is writing.
// The parent observes Docker directly; it does not call Isolate until cleanup.
func TestLFP02ToolDockerControllerDeath(t *testing.T) {
	if root := os.Getenv("LFP02_TOOL_CHILD_ROOT"); root != "" {
		s := pmMySQL(t)
		data, err := os.ReadFile(filepath.Join(root, "binding.json"))
		if err != nil {
			t.Fatal(err)
		}
		var b rt.LFPToolBinding
		if json.Unmarshal(data, &b) != nil {
			t.Fatal("binding")
		}
		e, err := rt.NewLFPToolDockerExecutor(rt.LFPToolDockerConfig{Root: root, Docker: "/usr/local/bin/docker", Image: rt.LFPToolImage}, s.PMRepo)
		if err != nil {
			t.Fatal(err)
		}
		r, err := rt.NewLFPToolRouter(filepath.Join(root, "router"), b, s.PMRepo, e, 30*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		args, _ := json.Marshal(map[string]any{"command": "node -e " + shellLFPQuote(lfpHeartbeat), "timeout_ms": 120000})
		result, err := r.Dispatch(context.Background(), rt.LFPToolCall{CallID: "killed-controller", ThreadID: b.ThreadID, TurnID: b.TurnID, Tool: "meldloop_exec", Arguments: args})
		if err != nil || !result.Running {
			t.Fatal(result, err)
		}
		if err := os.WriteFile(filepath.Join(root, "child-ready"), []byte("ready"), 0600); err != nil {
			t.Fatal(err)
		}
		select {}
	}
	f := newLFPToolFixture(t)
	data, _ := json.Marshal(f.b)
	if err := os.WriteFile(filepath.Join(f.root, "binding.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestLFP02ToolDockerControllerDeath$", "-test.timeout=60s")
	cmd.Env = append(os.Environ(), "LFP02_TOOL_CHILD_ROOT="+f.root)
	log, err := os.Create(filepath.Join(f.out, "killed-tool-controller.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	cmd.Stdout = log
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	lfpWaitFile(t, filepath.Join(f.root, "child-ready"))
	for _, n := range []string{"parent", "child", "detached"} {
		lfpWaitFile(t, filepath.Join(f.ws, n))
	}
	before := f.record(t)
	start := time.Now()
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	ended := false
	for time.Since(start) < 5*time.Second {
		b, err := exec.Command("/usr/local/bin/docker", "inspect", "--format", "{{.State.Running}}", before.ContainerID).Output()
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(string(b)) == "false" {
			ended = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	elapsed := time.Since(start)
	if !ended {
		t.Fatal("controller death did not stop container")
	}
	snapshot := map[string]string{}
	for _, n := range []string{"parent", "child", "detached"} {
		b, _ := os.ReadFile(filepath.Join(f.ws, n))
		snapshot[n] = string(b)
	}
	time.Sleep(10 * time.Second)
	for n, want := range snapshot {
		b, _ := os.ReadFile(filepath.Join(f.ws, n))
		if string(b) != want {
			t.Fatal("continued write", n)
		}
	}
	args, _ := json.Marshal(map[string]any{"command": "touch forbidden-successor"})
	if _, err := f.r.Dispatch(context.Background(), rt.LFPToolCall{CallID: "after-kill", ThreadID: f.b.ThreadID, TurnID: f.b.TurnID, Tool: "meldloop_exec", Arguments: args}); err == nil {
		t.Fatal("unknown restart dispatched")
	}
	if _, err := os.Stat(filepath.Join(f.ws, "forbidden-successor")); !os.IsNotExist(err) {
		t.Fatal("unknown wrote successor")
	}
	lfpEvidence(t, f.out, "tool-controller-death", map[string]any{"before": before, "after": f.record(t), "death_to_exit_seconds": elapsed.Seconds(), "no_writes_seconds": 10, "restart_unknown": "blocked", "authority": "PMRepo/MySQL"})
}

// Polling is read-only: a previously delivered, independently verified terminal
// receipt remains valid even when the supervisor has already closed its stdin.
func TestLFP02ToolDockerCompletedPoll(t *testing.T) {
	f := newLFPToolFixture(t)
	first := f.call(t, "meldloop_exec", map[string]any{"command": "printf before; while [ ! -f release ]; do sleep 0.01; done; printf after", "yield_ms": 1})
	if !first.Running {
		t.Fatal("fixture did not return an active session", first)
	}
	record := f.record(t)
	if err := os.WriteFile(filepath.Join(f.ws, "release"), []byte("release"), 0600); err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		raw, e := exec.Command("/usr/local/bin/docker", "inspect", "--format", "{{.State.Running}}", record.ContainerID).Output()
		if e != nil {
			t.Fatal(e)
		}
		if strings.TrimSpace(string(raw)) == "false" {
			break
		}
		if i == 100 {
			t.Fatal("fixture did not exit before poll")
		}
		time.Sleep(50 * time.Millisecond)
	}
	args, _ := json.Marshal(map[string]any{"session_id": first.SessionID, "input": "", "yield_ms": 500})
	call := rt.LFPToolCall{CallID: "completed-poll", ThreadID: f.b.ThreadID, TurnID: f.b.TurnID, Tool: "meldloop_write_stdin", Arguments: args}
	got, e := f.r.Dispatch(context.Background(), call)
	if e != nil || got.Running || got.ExitCode != 0 || first.Output+got.Output != "beforeafter" {
		t.Fatal("exited command lost its receipt", got, e)
	}
	repeated, e := f.r.Dispatch(context.Background(), call)
	if e != nil || repeated != got {
		t.Fatal("completed poll did not replay its receipt", repeated, e)
	}
	next := f.finish(t, f.call(t, "meldloop_exec", map[string]any{"command": "printf next", "yield_ms": 500}))
	if next.ExitCode != 0 || next.Output != "next" {
		t.Fatal(next)
	}
	lfpEvidence(t, f.out, "tool-completed-poll", map[string]any{"container_exited_before_poll": true, "initial": first, "poll": got, "replay": repeated, "next_command": next, "record": record})
}
