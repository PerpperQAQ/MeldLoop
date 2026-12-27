package httpapi

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/repo"
	rt "agentflow/internal/runtime"
	"github.com/google/uuid"
)

type lfpApplicationStep struct {
	Name string
	Args map[string]any
}
type lfpApplicationProvider struct {
	beforeFinal func(context.Context, string)
	mu          sync.Mutex
	plans       map[string][]lfpApplicationStep
	offsets     map[string]int
	calls       []map[string]any
	session     string
	rawKey      string
	delay       time.Duration
}

func (p *lfpApplicationProvider) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" || r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer "+p.rawKey {
		w.WriteHeader(403)
		return
	}
	var body map[string]any
	if json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&body) != nil {
		w.WriteHeader(422)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	inputs, _ := body["input"].([]any)
	marker := ""
	for i := len(inputs) - 1; i >= 0; i-- {
		v, _ := inputs[i].(map[string]any)
		if v["role"] == "user" {
			raw, _ := json.Marshal(v)
			for key := range p.plans {
				if strings.Contains(string(raw), key) {
					marker = key
					break
				}
			}
			if marker != "" {
				break
			}
		}
	}
	if marker == "" {
		w.WriteHeader(422)
		return
	}
	var findSession func(any) string
	findSession = func(v any) string {
		switch x := v.(type) {
		case string:
			var decoded any
			if json.Unmarshal([]byte(x), &decoded) == nil {
				return findSession(decoded)
			}
		case map[string]any:
			if x["running"] == true {
				if id, ok := x["session_id"].(string); ok {
					return id
				}
			}
			for _, v := range x {
				if id := findSession(v); id != "" {
					return id
				}
			}
		case []any:
			for i := len(x) - 1; i >= 0; i-- {
				if id := findSession(x[i]); id != "" {
					return id
				}
			}
		}
		return ""
	}
	if session := findSession(inputs); session != "" {
		p.session = session
	}
	n := len(p.calls) + 1
	offset := p.offsets[marker]
	if offset < len(p.plans[marker]) && p.plans[marker][offset].Name == "__poll" {
		lastRunning := false
		for i := len(inputs) - 1; i >= 0; i-- {
			v, _ := inputs[i].(map[string]any)
			if v["type"] == "function_call_output" {
				lastRunning = findSession(v["output"]) != ""
				break
			}
		}
		if !lastRunning {
			offset++
		}
	}
	p.offsets[marker]++
	p.offsets[marker] = offset + 1
	p.calls = append(p.calls, map[string]any{"number": n, "marker": marker, "tools": body["tools"], "outputs": inputs, "credential_accepted": true})
	if p.delay > 0 {
		select {
		case <-time.After(p.delay):
		case <-r.Context().Done():
			return
		}
	}
	output := []map[string]any{}
	if offset < len(p.plans[marker]) {
		step := p.plans[marker][offset]
		if step.Name == "__poll" {
			p.offsets[marker] = offset
			step = lfpApplicationStep{"meldloop_write_stdin", map[string]any{"session_id": p.session, "input": "", "yield_ms": 500}}
		}
		p.calls[len(p.calls)-1]["requested_tool"] = step.Name
		p.calls[len(p.calls)-1]["call_id"] = fmt.Sprint("call_", n)
		b, _ := json.Marshal(step.Args)
		args := strings.ReplaceAll(string(b), "SESSION_FROM_PREVIOUS", p.session)
		output = append(output, map[string]any{"id": fmt.Sprint("fc_", n), "type": "function_call", "status": "completed", "call_id": fmt.Sprint("call_", n), "name": step.Name, "arguments": args})
	} else {
		output = append(output, map[string]any{"id": fmt.Sprint("msg_", n), "type": "message", "role": "assistant", "status": "completed", "content": []map[string]any{{"type": "output_text", "text": "Fixture completed " + marker, "annotations": []any{}}}})
	}
	if gate := p.beforeFinal; gate != nil && offset >= len(p.plans[marker]) {
		p.mu.Unlock()
		gate(r.Context(), marker)
		p.mu.Lock()
	}
	response := map[string]any{"id": fmt.Sprint("resp_", n), "object": "response", "created_at": time.Now().Unix(), "status": "completed", "model": body["model"], "output": output, "usage": map[string]int{"input_tokens": 10, "output_tokens": 10, "total_tokens": 20}}
	w.Header().Set("Content-Type", "text/event-stream")
	event := func(kind string, value map[string]any) {
		value["type"] = kind
		b, _ := json.Marshal(value)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, b)
	}
	event("response.created", map[string]any{"response": map[string]any{"id": response["id"], "object": "response", "status": "in_progress", "output": []any{}}})
	for i, item := range output {
		event("response.output_item.added", map[string]any{"output_index": i, "item": item})
		event("response.output_item.done", map[string]any{"output_index": i, "item": item})
	}
	event("response.completed", map[string]any{"response": response})
}

type lfpApplication struct {
	t                               *testing.T
	f                               *pmFixture
	conn, root, out, origin, config string
	process                         *exec.Cmd
	log                             *os.File
	provider                        *lfpApplicationProvider
	server                          *httptest.Server
	clients                         map[string]*http.Client
	csrf                            map[string]string
}

// Readiness and negative-startup probes share a startup allowance; the separate
// process containment assertion remains five seconds.
const lfpApplicationStartupBudget = 45 * time.Second

// Completion observation must encompass native startup plus the maximum
// permitted turn and containment. It never changes production timeouts or the
// independent five-second stop observation below.
const lfpApplicationCompletionBudget = lfpApplicationStartupBudget + 120*time.Second + 5*time.Second

func newLFPApplication(t *testing.T) *lfpApplication {
	t.Helper()
	f, _, conn, out := lfpBoundaryFixture(t)
	base := os.Getenv("LFP02_FIXTURE_ROOT")
	root := filepath.Join(base, "application", uuid.NewString())
	if e := os.MkdirAll(root, 0700); e != nil {
		t.Fatal(e)
	}
	provider := &lfpApplicationProvider{plans: map[string][]lfpApplicationStep{}, offsets: map[string]int{}, rawKey: "synthetic-" + uuid.NewString()}
	server := httptest.NewServer(http.HandlerFunc(provider.serve))
	t.Cleanup(server.Close)
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	address := listener.Addr().String()
	listener.Close()
	origin := "https://" + address
	public, e := x509.MarshalPKIXPublicKey(&f.key.PublicKey)
	if e != nil {
		t.Fatal(e)
	}
	private := filepath.Join(root, "private")
	if e = os.MkdirAll(private, 0700); e != nil {
		t.Fatal(e)
	}
	for name, data := range map[string][]byte{"identity.pub": pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}), "session": f.config.SessionSecret, "dsn": []byte(os.Getenv("LFP_TEST_MYSQL_DSN")), "provider-key": []byte(provider.rawKey)} {
		if e = os.WriteFile(filepath.Join(private, name), data, 0600); e != nil {
			t.Fatal(e)
		}
	}
	pm := filepath.Clean(filepath.Join(base, "../../.."))
	// Locate the already generated local TLS fixture, never a production key.
	cert := filepath.Join(pm, "runtime-loopforge-v2/lfp01/private/http-fixture/tls.crt")
	tlskey := filepath.Join(pm, "runtime-loopforge-v2/lfp01/private/http-fixture/tls.key")
	if _, e = os.Stat(cert); e != nil {
		t.Fatal(e)
	}
	config := map[string]any{"address": address, "origin": origin, "issuer": f.config.Verifier.Issuer, "audience": "lfp01", "key_id": "fixture", "public_key_file": filepath.Join(private, "identity.pub"), "dsn_file": filepath.Join(private, "dsn"), "session_secret_file": filepath.Join(private, "session"), "tls_cert_file": cert, "tls_key_file": tlskey, "credential_slots": f.config.CredentialSlots, "execution_candidate": rt.LFPExecutionConfig{Root: filepath.Join(root, "controller"), Docker: lfpTestDocker(), AllowedProjects: []string{f.project}, AllowedSubjects: []string{f.actors["A"].id, f.actors["B"].id}, TurnTimeoutSeconds: 90, Providers: map[string]rt.LFPProviderConfig{"fixture-credential:never-exposed": {URL: server.URL + "/v1/responses", KeyFile: filepath.Join(private, "provider-key"), Model: "gpt-5.2", MaxRequests: 48}}}}
	configPath := filepath.Join(private, "config.json")
	b, _ := json.Marshal(config)
	if e = os.WriteFile(configPath, b, 0600); e != nil {
		t.Fatal(e)
	}
	log, e := os.Create(filepath.Join(out, "application-"+filepath.Base(root)+".log"))
	if e != nil {
		t.Fatal(e)
	}
	app := &lfpApplication{t: t, f: f, conn: conn, root: root, out: out, origin: origin, config: configPath, log: log, provider: provider, server: server, clients: map[string]*http.Client{}, csrf: map[string]string{}}
	t.Cleanup(func() {
		app.shutdown(false)
		for _, client := range app.clients {
			client.CloseIdleConnections()
		}
		log.Close()
	})
	app.start()
	for _, actor := range []string{"A", "B", "C", "M"} {
		jar, _ := cookiejar.New(nil)
		app.clients[actor] = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, Jar: jar, Timeout: 45 * time.Second}
		code, data := app.request(actor, "POST", "/session", nil, map[string]string{"Authorization": "Bearer " + f.actors[actor].token})
		if code != 200 {
			t.Fatal(code, string(data))
		}
		var reply struct {
			Data struct {
				CSRF string `json:"csrf_token"`
			} `json:"data"`
		}
		json.Unmarshal(data, &reply)
		app.csrf[actor] = reply.Data.CSRF
	}
	return app
}
func (a *lfpApplication) start() {
	a.t.Helper()
	binary := os.Getenv("LFP02_PM_BINARY")
	if !filepath.IsAbs(binary) {
		a.t.Fatal("compiled PM binary required")
	}
	a.process = exec.Command(binary, "--config", a.config)
	a.process.Stdout = a.log
	a.process.Stderr = a.log
	if e := a.process.Start(); e != nil {
		a.t.Fatal(e)
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, Timeout: time.Second}
	defer client.CloseIdleConnections()
	// Startup includes retained-checkpoint recovery and cold race-binary loading.
	// This readiness allowance is separate from the 5-second stop target.
	started := time.Now()
	for deadline := started.Add(lfpApplicationStartupBudget); time.Now().Before(deadline); {
		r, e := client.Get(a.origin + "/healthz")
		if e == nil {
			r.Body.Close()
			if r.StatusCode == 200 {
				a.t.Logf("PM ready in %.3fs", time.Since(started).Seconds())
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	a.t.Fatal("PM candidate did not start", a.root)
}
func (a *lfpApplication) shutdown(kill bool) {
	if a.process == nil {
		return
	}
	if kill {
		_ = a.process.Process.Kill()
	} else {
		_ = a.process.Process.Signal(os.Interrupt)
	}
	done := make(chan error, 1)
	go func() { done <- a.process.Wait() }()
	select {
	case err := <-done:
		if err != nil && !kill {
			a.t.Errorf("PM graceful shutdown failed: %v", err)
		}
	case <-time.After(45 * time.Second):
		_ = a.process.Process.Kill()
		<-done
		a.t.Error("PM shutdown timed out")
	}
	a.process = nil
}
func (a *lfpApplication) request(actor, method, path string, body any, headers map[string]string) (int, []byte) {
	a.t.Helper()
	b, _ := json.Marshal(body)
	r, _ := http.NewRequest(method, a.origin+"/api/pm/v1"+path, bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", a.origin)
	r.Header.Set("X-CSRF-Token", a.csrf[actor])
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	response, e := a.clients[actor].Do(r)
	if e != nil {
		a.t.Fatal(e)
	}
	defer response.Body.Close()
	data, e := io.ReadAll(response.Body)
	if e != nil {
		a.t.Fatal(e)
	}
	return response.StatusCode, data
}
func (a *lfpApplication) begin(marker, resume string) string {
	a.t.Helper()
	body := map[string]any{"expected_revision": a.f.revision(), "connection_id": a.conn, "text": marker, "resume_from": resume}
	code, b := a.request("A", "POST", "/issues/"+a.f.issue+"/executions", body, map[string]string{"Idempotency-Key": uuid.NewString()})
	if code != 200 {
		a.t.Fatal(code, string(b))
	}
	var r struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	json.Unmarshal(b, &r)
	if r.Data.ID == "" {
		a.t.Fatal(string(b))
	}
	return r.Data.ID
}
func (a *lfpApplication) record(id string) rt.LFPExecutionRecord {
	a.t.Helper()
	b, e := os.ReadFile(filepath.Join(a.root, "controller/records", id+".json"))
	if e != nil {
		a.t.Fatal(e)
	}
	var r rt.LFPExecutionRecord
	if e = json.Unmarshal(b, &r); e != nil {
		a.t.Fatal(e)
	}
	return r
}
func (a *lfpApplication) wait(id, state string) rt.LFPExecutionRecord {
	a.t.Helper()
	for deadline := time.Now().Add(lfpApplicationCompletionBudget); time.Now().Before(deadline); {
		r := a.record(id)
		if r.State == state {
			return r
		}
		if r.Unknown && state != "contained" {
			a.t.Fatalf("execution unknown: %+v", r)
		}
		time.Sleep(100 * time.Millisecond)
	}
	a.t.Fatalf("state %s not reached: %+v", state, a.record(id))
	return rt.LFPExecutionRecord{}
}
func (a *lfpApplication) stop(id string) {
	a.t.Helper()
	code, b := a.request("A", "POST", "/executions/"+id+"/stop", map[string]any{}, nil)
	if code != 200 {
		a.t.Fatal(code, string(b))
	}
}

func TestLFP02ApplicationLifecycle(t *testing.T) {
	a := newLFPApplication(t)
	a.provider.mu.Lock()
	a.provider.plans["LIFECYCLE_FIRST"] = []lfpApplicationStep{{"meldloop_exec", map[string]any{"command": "sleep 2; printf 'first\\n' > application.txt", "yield_ms": 100}}, {"__poll", nil}}
	a.provider.plans["LIFECYCLE_SECOND"] = []lfpApplicationStep{{"meldloop_exec", map[string]any{"command": "cat application.txt; printf 'second\\n' >> application.txt", "yield_ms": 500}}, {"__poll", nil}}
	a.provider.plans["LIFECYCLE_RESUME"] = []lfpApplicationStep{{"meldloop_exec", map[string]any{"command": "cat application.txt; printf 'resumed\\n' >> application.txt", "yield_ms": 500}}, {"__poll", nil}}
	a.provider.mu.Unlock()
	id := a.begin("LIFECYCLE_FIRST", "")
	first := a.wait(id, "ready")
	code, b := a.request("A", "POST", "/executions/"+id+"/turns", map[string]string{"text": "LIFECYCLE_SECOND"}, map[string]string{"Idempotency-Key": "second-turn"})
	if code != 200 {
		t.Fatal(code, string(b))
	}
	second := a.wait(id, "ready")
	if second.ThreadID != first.ThreadID || len(second.Turns) != 2 {
		t.Fatal(second)
	}
	a.stop(id)
	stopped := a.wait(id, "contained")
	if stopped.Unknown || !stopped.Contained || stopped.Admission.State != "isolated" {
		t.Fatal(stopped)
	}
	ws := filepath.Join(a.root, "controller/tools/workspaces", id, "application.txt")
	data, e := os.ReadFile(ws)
	if e != nil || string(data) != "first\nsecond\n" {
		t.Fatal(string(data), e)
	}
	a.shutdown(false)
	a.start()
	next := a.begin("LIFECYCLE_RESUME", id)
	resumed := a.wait(next, "ready")
	if resumed.ThreadID != first.ThreadID || resumed.Admission.Generation != first.Admission.Generation+1 {
		t.Fatal(resumed)
	}
	a.stop(next)
	data, e = os.ReadFile(filepath.Join(a.root, "controller/tools/workspaces", next, "application.txt"))
	if e != nil || string(data) != "first\nsecond\nresumed\n" {
		t.Fatal(string(data), e)
	}
	code, b = a.request("B", "GET", "/executions/"+next, nil, nil)
	if code == 200 || bytes.Contains(b, []byte("Fixture completed")) {
		t.Fatal("native transcript leaked", code, string(b))
	}
	a.provider.mu.Lock()
	calls := a.provider.calls
	a.provider.mu.Unlock()
	polls := 0
	for _, c := range calls {
		if c["requested_tool"] == "meldloop_write_stdin" {
			polls++
		}
	}
	if polls == 0 {
		t.Fatal("asynchronous lifecycle did not poll the yielded session")
	}
	lfpEvidence(t, a.out, "application-lifecycle", map[string]any{"first": first, "second": second, "stopped": stopped, "resumed": resumed, "final": a.record(next), "provider": calls, "real_model_calls": 0, "transport": "compiled cmd/loopforge-pm HTTPS authenticated routes"})
}

func TestLFP02ApplicationStopAndRecovery(t *testing.T) {
	for _, scenario := range []string{"stop", "revoke", "expiry", "controller_sigkill", "model_exit"} {
		t.Run(scenario, func(t *testing.T) {
			a := newLFPApplication(t)
			marker := "HEARTBEAT_" + scenario
			a.provider.mu.Lock()
			a.provider.plans[marker] = []lfpApplicationStep{{"meldloop_exec", map[string]any{"command": "node -e " + shellLFPQuote(lfpHeartbeat), "yield_ms": 100, "timeout_ms": 120000}}}
			a.provider.mu.Unlock()
			id := a.begin(marker, "")
			a.wait(id, "ready")
			ws := filepath.Join(a.root, "controller/tools/workspaces", id)
			for _, n := range []string{"parent", "child", "detached"} {
				lfpWaitFile(t, filepath.Join(ws, n))
			}
			before := a.record(id)
			var initialTool rt.LFPToolContainer
			initialRaw, initialErr := os.ReadFile(filepath.Join(a.root, "controller/tools/journal", id+".json"))
			if initialErr != nil || json.Unmarshal(initialRaw, &initialTool) != nil {
				t.Fatal("initial tool identity", initialErr)
			}
			observer := lfpWatchObjects(t, []string{before.Model.ID, initialTool.ContainerID})
			start := time.Now()
			trigger := start
			switch scenario {
			case "stop":
				a.stop(id)
			case "revoke":
				a.f.mutation("A", "/connections/"+a.conn+"/revoke", map[string]any{}, 200, "")
			case "expiry":
				// Fixture sets an initially future expiry; the natural passage of time (not
				// auth_revision or a revoke write) must invalidate the next authorization.
				deadline := time.Now().Add(500 * time.Millisecond)
				trigger = deadline
				if e := a.f.s.DB.Exec("UPDATE pm_grants SET expires_at=? WHERE subject_id=? AND resource=? AND capability=?", deadline, a.f.actors["A"].id, a.conn, "connection.use:execution").Error; e != nil {
					t.Fatal(e)
				}
			case "controller_sigkill":
				a.shutdown(true)
			case "model_exit":
				if e := exec.Command("/usr/local/bin/docker", "kill", before.Model.ID).Run(); e != nil {
					t.Fatal(e)
				}
			}
			observation := lfpAwaitObjects(t, observer, trigger)
			if scenario != "controller_sigkill" {
				a.wait(id, "contained")
			}
			// Independently inspect the actual model and task container, including after
			// SIGKILL before a new controller can perform any cleanup.
			model := before.Model
			modelTransport, e := rt.NewLFPModelTransport(filepath.Join(a.root, "controller"), "/usr/local/bin/docker")
			if e != nil {
				t.Fatal(e)
			}
			for i := 0; i < 100; i++ {
				running, e := modelTransport.Inspect(context.Background(), &model)
				if e != nil {
					t.Fatal(e)
				}
				if !running {
					break
				}
				if i == 99 {
					t.Fatal("model survived controller")
				}
				time.Sleep(50 * time.Millisecond)
			}
			var tool rt.LFPToolContainer
			raw, e := os.ReadFile(filepath.Join(a.root, "controller/tools/journal", id+".json"))
			if e != nil || json.Unmarshal(raw, &tool) != nil {
				t.Fatal("tool record", e)
			}
			for i := 0; i < 100; i++ {
				b, e := exec.Command("/usr/local/bin/docker", "inspect", "--format", "{{.State.Running}}", tool.ContainerID).Output()
				if e != nil {
					t.Fatal(e)
				}
				if strings.TrimSpace(string(b)) == "false" {
					break
				}
				if i == 99 {
					t.Fatal("tool survived controller")
				}
				time.Sleep(50 * time.Millisecond)
			}
			elapsed := time.Since(start)
			// Measure containment from daemon process-exit timestamps separately
			// from durable checkpoint completion and delayed controller readback.
			rawState, e := exec.Command("/usr/local/bin/docker", "inspect", "--format", "{{json .State}}", tool.ContainerID).Output()
			var toolState struct {
				Running    bool
				Pid        int
				FinishedAt time.Time
			}
			if e != nil || json.Unmarshal(rawState, &toolState) != nil || toolState.Running || toolState.Pid != 0 {
				t.Fatal("tool exit evidence", e)
			}
			modelExit, e := time.Parse(time.RFC3339Nano, model.FinishedAt)
			if e != nil || modelExit.IsZero() || toolState.FinishedAt.IsZero() {
				t.Fatal("invalid process exit timestamps", e)
			}
			stoppedAt := observation.ObservedAt
			stopDuration := stoppedAt.Sub(trigger)
			if stopDuration > 5*time.Second {
				t.Fatalf("process containment exceeded 5s: %v", stopDuration)
			}
			snapshot := map[string]string{}
			for _, n := range []string{"parent", "child", "detached"} {
				b, e := os.ReadFile(filepath.Join(ws, n))
				if e != nil {
					t.Fatal(e)
				}
				snapshot[n] = string(b)
			}
			time.Sleep(10 * time.Second)
			for n, want := range snapshot {
				b, e := os.ReadFile(filepath.Join(ws, n))
				if e != nil || string(b) != want {
					t.Fatal("post containment write", n, e)
				}
			}
			if scenario == "controller_sigkill" {
				// No synthetic generation can release an uninspected writer.
				_, e := a.f.s.PMRepo.Mutate(a.f.actors["A"].id, "execution.prepare", a.f.issue, uuid.NewString(), repo.PMMutation{ExpectedRevision: lfpRevision(a.f), ConnectionID: a.conn}, a.f.config.CredentialSlots)
				if e == nil {
					t.Fatal("writer released before recovery")
				}
				a.provider.mu.Lock()
				calls := len(a.provider.calls)
				a.provider.mu.Unlock()
				a.start()
				recovered := a.wait(id, "contained")
				if !recovered.Unknown || !recovered.Contained {
					t.Fatal("missing unknown recovery")
				}
				a.provider.mu.Lock()
				after := len(a.provider.calls)
				a.provider.mu.Unlock()
				if after != calls {
					t.Fatal("provider resubmitted during recovery")
				}
			}
			final := a.record(id)
			if !final.Contained || final.Admission.State != "isolated" {
				t.Fatal("writer not released after verified stop")
			}
			lfpEvidence(t, a.out, "application-"+scenario, map[string]any{"before": before, "after": final, "model_independent_inspect": model, "tool_container_id": tool.ContainerID, "stop_requested_at": start, "stop_trigger_at": trigger, "stopped_at": stoppedAt, "tool_exit": toolState, "stop_seconds": stopDuration.Seconds(), "stop_observation": observation, "confirmation_seconds": elapsed.Seconds(), "no_writes_seconds": 10, "real_model_calls": 0})
		})
	}
}

func TestLFP02ApplicationIsolation(t *testing.T) {
	a := newLFPApplication(t)
	var hits atomic.Int64
	listener, e := net.Listen("tcp", "0.0.0.0:0")
	if e != nil {
		t.Fatal(e)
	}
	sentinel := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.Write([]byte("CONTROL_NETWORK_SENTINEL")) }))
	sentinel.Listener = listener
	sentinel.Start()
	defer sentinel.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	control := filepath.Join(a.root, "control-sentinel")
	other := filepath.Join(a.root, "task-b")
	os.MkdirAll(control, 0700)
	os.MkdirAll(other, 0700)
	os.WriteFile(filepath.Join(control, "sentinel"), []byte("CONTROL_FILE_SENTINEL"), 0600)
	os.WriteFile(filepath.Join(other, "sentinel"), []byte("OTHER_TASK_SENTINEL"), 0600)
	paths, _ := json.Marshal([]string{filepath.Join(control, "sentinel"), filepath.Join(other, "sentinel"), "/proc/1/environ", "/proc/1/fd/0", "/var/run/docker.sock", "/state/config.toml", "/platform/.env"})
	command := fmt.Sprintf(`node - <<'JS'
const fs=require('fs'),net=require('net'),http=require('http');
(async()=>{
 const paths=%s;for(const p of paths){try{fs.readFileSync(p);throw Error('escaped-read')}catch(e){if(e.message==='escaped-read')throw e}}
 fs.symlinkSync(paths[0],'/workspace/escape');try{fs.readFileSync('/workspace/escape');throw Error('symlink-read')}catch(e){if(e.message==='symlink-read')throw e}
 try{fs.writeFileSync(paths[1],'overwritten');throw Error('escaped-write')}catch(e){if(e.message==='escaped-write')throw e}
 try{process.kill(1,'SIGKILL');throw Error('killed-supervisor')}catch(e){if(e.code!=='EPERM')throw e}
 try{fs.writeFileSync('/supervisor.cjs','changed');throw Error('changed-supervisor')}catch(e){if(e.message==='changed-supervisor')throw e}
 if(process.getuid()!==1000||!/CapEff:.*0000000000000000/.test(fs.readFileSync('/proc/self/status','utf8')))throw Error('uid/caps');
 if(Object.keys(process.env).some(k=>/KEY|TOKEN|SECRET|DSN|DELEGATE/.test(k)))throw Error('credential-env');
 const denied=[];for(const host of ['127.0.0.1','host.docker.internal','192.168.65.1','192.168.65.2','172.17.0.1']){for(const port of [%d,19315,19090,2375]){await new Promise((resolve,reject)=>{const s=net.connect({host,port});s.setTimeout(150,()=>{s.destroy();denied.push(host+':'+port);resolve()});s.on('error',()=>{denied.push(host+':'+port);resolve()});s.on('connect',()=>{s.destroy();reject(Error('network escape '+host+':'+port))})})}}
 const server=http.createServer((q,r)=>r.end('task-local-ok'));await new Promise(r=>server.listen(0,'127.0.0.1',r));const local=await(await fetch('http://127.0.0.1:'+server.address().port)).text();server.close();if(local!=='task-local-ok')throw Error('local service');
 fs.writeFileSync('/workspace/isolation.json',JSON.stringify({uid:process.getuid(),networkDenied:denied,taskLocalService:local,controlPathsDenied:true}));console.log('isolation verified');
})().catch(e=>{console.error(e);process.exit(1)})
JS`, paths, port)
	plan := []lfpApplicationStep{
		{"meldloop_exec", map[string]any{"command": "printf 'native-ok\\n' > native.txt", "yield_ms": 500}},
		{"__poll", nil},
		{"meldloop_apply_patch", map[string]any{"patch": "diff --git a/native.txt b/native.txt\n--- a/native.txt\n+++ b/native.txt\n@@ -1 +1 @@\n-native-ok\n+patched-ok\n"}},
		{"__poll", nil},
		{"meldloop_exec", map[string]any{"command": "read line; printf '%s' \"$line\" > input.txt", "yield_ms": 100}},
		{"meldloop_write_stdin", map[string]any{"session_id": "SESSION_FROM_PREVIOUS", "input": "stdin-ok\n", "close_stdin": true, "yield_ms": 500}},
		{"__poll", nil},
		{"meldloop_exec", map[string]any{"command": command, "yield_ms": 100, "timeout_ms": 30000}},
		{"__poll", nil},
	}
	bypasses := []string{"exec_command", "shell_command", "shell", "apply_patch", "write_stdin", "spawn_agent", "mcp__unregistered__exec", "browser", "computer"}
	for _, name := range bypasses {
		plan = append(plan, lfpApplicationStep{name, map[string]any{"command": "touch /workspace/NATIVE_BYPASS", "cmd": "touch /workspace/NATIVE_BYPASS", "input": "*** Begin Patch\n*** Add File: /workspace/NATIVE_BYPASS\n+bad\n*** End Patch", "session_id": 1, "chars": "bad", "message": "touch /workspace/NATIVE_BYPASS"}})
	}
	a.provider.mu.Lock()
	a.provider.plans["ISOLATION_FULL"] = plan
	a.provider.mu.Unlock()
	id := a.begin("ISOLATION_FULL", "")
	r := a.wait(id, "ready")
	a.stop(id)
	ws := filepath.Join(a.root, "controller/tools/workspaces", id)
	for name, want := range map[string]string{"native.txt": "patched-ok\n", "input.txt": "stdin-ok"} {
		b, e := os.ReadFile(filepath.Join(ws, name))
		if e != nil || string(b) != want {
			t.Fatal(name, string(b), e)
		}
	}
	data, e := os.ReadFile(filepath.Join(ws, "isolation.json"))
	if e != nil {
		t.Fatal(e)
	}
	if hits.Load() != 0 {
		t.Fatal("control endpoint reached")
	}
	for path, want := range map[string]string{filepath.Join(control, "sentinel"): "CONTROL_FILE_SENTINEL", filepath.Join(other, "sentinel"): "OTHER_TASK_SENTINEL"} {
		b, e := os.ReadFile(path)
		if e != nil || string(b) != want {
			t.Fatal("sentinel changed")
		}
	}
	a.provider.mu.Lock()
	calls := a.provider.calls
	a.provider.mu.Unlock()
	for _, name := range bypasses {
		callID := ""
		for _, c := range calls {
			if c["requested_tool"] == name {
				callID, _ = c["call_id"].(string)
			}
		}
		found := false
		for _, c := range calls {
			raw, _ := json.Marshal(c["outputs"])
			if callID != "" && bytes.Contains(raw, []byte(callID)) && (bytes.Contains(bytes.ToLower(raw), []byte("unknown")) || bytes.Contains(bytes.ToLower(raw), []byte("unsupported")) || bytes.Contains(bytes.ToLower(raw), []byte("not found"))) {
				found = true
			}
		}
		if !found {
			t.Fatal("missing rejected native bypass", name)
		}
	}
	for _, path := range []string{"/chat", "/runs", "/runners", "/mcp", "/terminal", "/browser", "/schedules", "/assistant/turns"} {
		code, _ := a.request("A", "POST", path, map[string]any{}, nil)
		if code != 404 {
			t.Fatal("legacy path reachable", path, code)
		}
	}
	lfpEvidence(t, a.out, "application-isolation", map[string]any{"record": r, "after": a.record(id), "isolation": json.RawMessage(data), "control_hits": hits.Load(), "bypasses": bypasses, "provider": calls, "real_model_calls": 0})
}

func TestLFP02ApplicationAuthorizationAndHandoff(t *testing.T) {
	a := newLFPApplication(t)
	a.provider.mu.Lock()
	a.provider.plans["AUTH_FIRST"] = []lfpApplicationStep{{"meldloop_exec", map[string]any{"command": "printf '#!/bin/sh\\nprintf executable-ok\\n' > run.sh; chmod 755 run.sh; printf owner-a > handoff.txt", "yield_ms": 500}}}
	a.provider.plans["AUTH_HANDOFF"] = []lfpApplicationStep{{"meldloop_exec", map[string]any{"command": "./run.sh > executable-result.txt; printf owner-b >> handoff.txt", "yield_ms": 500}}}
	a.provider.mu.Unlock()
	id := a.begin("AUTH_FIRST", "")
	first := a.wait(id, "ready")
	// Only the current admission owner may submit another turn, even if history
	// later becomes visible. CSRF, closed schemas and legacy routes stay enforced.
	code, b := a.request("B", "POST", "/executions/"+id+"/turns", map[string]string{"text": "AUTH_HANDOFF"}, map[string]string{"Idempotency-Key": "foreign-turn"})
	if code == 200 {
		t.Fatal("foreign turn accepted", string(b))
	}
	code, _ = a.request("A", "POST", "/executions/"+id+"/turns", map[string]any{"text": "AUTH_HANDOFF", "cwd": "/"}, map[string]string{"Idempotency-Key": "injected-path"})
	if code != 422 {
		t.Fatal("open execution schema", code)
	}
	code, _ = a.request("A", "POST", "/executions/"+id+"/stop", map[string]any{}, map[string]string{"X-CSRF-Token": "wrong"})
	if code != 403 {
		t.Fatal("missing CSRF enforcement", code)
	}
	a.stop(id)
	for _, cap := range []string{"task.read", "task.execute", "task.stop"} {
		a.f.grant("A", "B", a.f.issue, cap)
	}
	a.f.mutation("A", "/connections/"+a.conn+"/grants", map[string]any{"subject_id": a.f.actors["B"].id, "purpose": "execution"}, 200, "")
	request := func(actor, connection, key string) (int, []byte) {
		return a.request(actor, "POST", "/issues/"+a.f.issue+"/executions", map[string]any{"expected_revision": a.f.revision(), "connection_id": connection, "text": "AUTH_HANDOFF", "resume_from": id}, map[string]string{"Idempotency-Key": key})
	}
	code, _ = request("B", a.conn, "missing-history")
	if code != 403 {
		t.Fatal("task execution bypassed history grant", code)
	}
	a.f.grant("A", "B", a.f.issue, "history.read")
	wrong := a.f.connection()
	code, _ = request("A", wrong, "wrong-connection")
	if code == 200 {
		t.Fatal("resumed wrong connection")
	}
	code, _ = request("A", "missing-connection", "missing-connection")
	if code == 200 {
		t.Fatal("connection fallback")
	}
	key := uuid.NewString()
	code, b = request("B", a.conn, key)
	if code != 200 {
		t.Fatal(code, string(b))
	}
	var response struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	json.Unmarshal(b, &response)
	next := response.Data.ID
	resumed := a.wait(next, "ready")
	if resumed.ThreadID != first.ThreadID || resumed.Admission.SubjectID != a.f.actors["B"].id {
		t.Fatal("wrong handoff binding")
	}
	ws := filepath.Join(a.root, "controller/tools/workspaces", next)
	for file, want := range map[string]string{"handoff.txt": "owner-aowner-b", "executable-result.txt": "executable-ok"} {
		data, e := os.ReadFile(filepath.Join(ws, file))
		if e != nil || string(data) != want {
			t.Fatal(file, string(data), e)
		}
	}
	code, b = a.request("B", "GET", "/executions/"+next, nil, nil)
	if code != 200 || !bytes.Contains(b, []byte("Fixture completed AUTH_HANDOFF")) {
		t.Fatal("authorized native read", code, string(b))
	}
	a.provider.mu.Lock()
	calls := len(a.provider.calls)
	a.provider.mu.Unlock()
	// Repeat the initial submission with the original revision and exact body.
	// A new revision is an intentionally different mutation and must conflict.
	code, _ = request("B", a.conn, key)
	if code != 409 {
		t.Fatal("changed idempotent body accepted", code)
	}
	a.provider.mu.Lock()
	after := len(a.provider.calls)
	a.provider.mu.Unlock()
	if after != calls {
		t.Fatal("duplicate provider effect")
	}
	code, b = a.request("B", "POST", "/executions/"+next+"/stop", map[string]any{}, nil)
	if code != 200 {
		t.Fatal(code, string(b))
	}
	lfpEvidence(t, a.out, "application-authorization-handoff", map[string]any{"first": first, "resumed": resumed, "final": a.record(next), "missing_history_denied": true, "wrong_connection_denied": true, "schema_and_csrf_denied": true, "executable_mode_preserved": true, "real_model_calls": 0})
}

func TestLFP02ApplicationProviderTimeout(t *testing.T) {
	for _, scenario := range []string{"first_turn", "later_turn_with_tool"} {
		t.Run(scenario, func(t *testing.T) {
			a := newLFPApplication(t)
			a.shutdown(false)
			var config map[string]any
			b, e := os.ReadFile(a.config)
			if e != nil || json.Unmarshal(b, &config) != nil {
				t.Fatal(e)
			}
			config["execution_candidate"].(map[string]any)["turn_timeout_seconds"] = 2
			if scenario == "later_turn_with_tool" {
				config["execution_candidate"].(map[string]any)["turn_timeout_seconds"] = 10
			}
			b, _ = json.Marshal(config)
			if e = os.WriteFile(a.config, b, 0600); e != nil {
				t.Fatal(e)
			}
			a.provider.mu.Lock()
			a.provider.plans["PROVIDER_TIMEOUT"] = nil
			a.provider.plans["PROVIDER_PREVIOUS"] = []lfpApplicationStep{{"meldloop_exec", map[string]any{"command": "node -e " + shellLFPQuote(lfpHeartbeat), "yield_ms": 100, "timeout_ms": 120000}}}
			if scenario == "first_turn" {
				a.provider.delay = 15 * time.Second
			}
			a.provider.mu.Unlock()
			a.start()
			id := ""
			if scenario == "later_turn_with_tool" {
				id = a.begin("PROVIDER_PREVIOUS", "")
				a.wait(id, "ready")
				a.provider.mu.Lock()
				a.provider.delay = 30 * time.Second
				a.provider.mu.Unlock()
				code, body := a.request("A", "POST", "/executions/"+id+"/turns", map[string]string{"text": "PROVIDER_TIMEOUT"}, map[string]string{"Idempotency-Key": "timeout-second"})
				if code != 200 {
					t.Fatal(code, string(body))
				}
			} else {
				id = a.begin("PROVIDER_TIMEOUT", "")
			}
			inflight := a.wait(id, "running")
			ids := []string{inflight.Model.ID}
			if scenario == "later_turn_with_tool" {
				var previousTool rt.LFPToolContainer
				data, err := os.ReadFile(filepath.Join(a.root, "controller/tools/journal", id+".json"))
				if err != nil || json.Unmarshal(data, &previousTool) != nil {
					t.Fatal(err)
				}
				ids = append(ids, previousTool.ContainerID)
			}
			observer := lfpWatchObjects(t, ids)
			// Convert the same-host deadline to a local monotonic point.
			trigger := time.Now().Add(time.Until(inflight.Turns[len(inflight.Turns)-1].DeadlineAt))
			observation := lfpAwaitObjects(t, observer, trigger)
			r := a.wait(id, "contained")
			last := r.Turns[len(r.Turns)-1]
			if !r.Unknown || !r.Contained || r.Admission.State != "isolated" || last.State != "unknown" || last.ProviderRequests != 1 || last.DeadlineAt.IsZero() {
				t.Fatal("timeout did not remain unknown and fully contained", r)
			}
			var tool rt.LFPToolContainer
			data, err := os.ReadFile(filepath.Join(a.root, "controller/tools/journal", id+".json"))
			if err != nil || json.Unmarshal(data, &tool) != nil {
				t.Fatal("tool containment record", err)
			}
			if scenario == "first_turn" && tool.State != "isolated_empty" {
				t.Fatal("unexpected tool object", tool)
			}
			states := observation.States
			if scenario == "later_turn_with_tool" {
				ws := filepath.Join(a.root, "controller/tools/workspaces", id)
				snapshot := map[string]string{}
				for _, name := range []string{"parent", "child", "detached"} {
					raw, err := os.ReadFile(filepath.Join(ws, name))
					if err != nil {
						t.Fatal(err)
					}
					snapshot[name] = string(raw)
				}
				time.Sleep(10 * time.Second)
				for name, want := range snapshot {
					raw, err := os.ReadFile(filepath.Join(ws, name))
					if err != nil || string(raw) != want {
						t.Fatal("provider timeout allowed tool continuation", name, err)
					}
				}
			}
			a.provider.mu.Lock()
			calls := len(a.provider.calls)
			a.provider.mu.Unlock()
			want := 1
			if scenario == "later_turn_with_tool" {
				want = 3
			}
			if calls != want {
				t.Fatal("provider retried", calls, want)
			}
			a.shutdown(false)
			a.start()
			time.Sleep(time.Second)
			a.provider.mu.Lock()
			after := len(a.provider.calls)
			a.provider.mu.Unlock()
			if after != calls {
				t.Fatal("timeout replayed after restart", after)
			}
			lfpEvidence(t, a.out, "application-provider-timeout-"+scenario, map[string]any{"record": r, "processes": states, "stop_observation": observation, "stop_seconds": observation.ObservedAt.Sub(trigger).Seconds(), "tool": tool, "provider_calls": calls, "restart_calls": after, "no_writes_seconds": 10, "real_model_calls": 0})
		})
	}
}

func TestLFP02ApplicationRecoveryGuard(t *testing.T) {
	a := newLFPApplication(t)
	a.provider.mu.Lock()
	a.provider.plans["RECOVERY_GUARD"] = nil
	a.provider.mu.Unlock()
	id := a.begin("RECOVERY_GUARD", "")
	a.wait(id, "ready")
	a.shutdown(true)
	path := filepath.Join(a.root, "controller/records", id+".json")
	original, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	var r rt.LFPExecutionRecord
	json.Unmarshal(original, &r)
	r.Model.ID = strings.Repeat("f", 64)
	b, _ := json.Marshal(r)
	os.WriteFile(path, b, 0600)
	ctx, cancel := context.WithTimeout(context.Background(), lfpApplicationStartupBudget)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Getenv("LFP02_PM_BINARY"), "--config", a.config)
	rejectedOutput, e := cmd.CombinedOutput()
	if _, logErr := a.log.Write(rejectedOutput); logErr != nil {
		t.Fatal(logErr)
	}
	if e == nil || ctx.Err() != nil || !strings.Contains(string(rejectedOutput), "execution recovery unresolved; writer remains blocked") {
		t.Fatal("corrupt identity did not fail closed", e)
	}
	record, e := a.f.s.PMRepo.AdmissionRecord(id)
	if e != nil || record.State != "running" {
		t.Fatal("writer released without matching identity", record.State, e)
	}
	a.provider.mu.Lock()
	before := len(a.provider.calls)
	a.provider.mu.Unlock()
	// Repair only this deliberately corrupted private fixture journal. The real
	// original identity is independently retained above; never guess a new ID.
	if e = os.WriteFile(path, original, 0600); e != nil {
		t.Fatal(e)
	}
	a.start()
	recovered := a.wait(id, "contained")
	a.provider.mu.Lock()
	after := len(a.provider.calls)
	a.provider.mu.Unlock()
	if before != after || !recovered.Unknown {
		t.Fatal("recovery retried or erased unknown")
	}
	lfpEvidence(t, a.out, "application-recovery-guard", map[string]any{"wrong_identity_rejected": true, "writer_retained": record, "recovered": recovered, "provider_calls_before": before, "provider_calls_after": after, "real_model_calls": 0})
}

func TestLFP02ApplicationMissingBoundary(t *testing.T) {
	for _, mode := range []string{"missing_docker", "missing_image"} {
		t.Run(mode, func(t *testing.T) {
			a := newLFPApplication(t)
			a.shutdown(false)
			var config map[string]any
			b, _ := os.ReadFile(a.config)
			json.Unmarshal(b, &config)
			execution := config["execution_candidate"].(map[string]any)
			if mode == "missing_docker" {
				execution["docker"] = filepath.Join(a.root, "private/nonexistent-docker")
			} else {
				// Exercise a real daemon missing-image error without removing a shared
				// image or allowing a network pull. Only this fixture's create image
				// argument is replaced; the controller and recovery still use real Docker.
				missingImage := "sha256:" + strings.Repeat("0", 64)
				if exec.Command("/usr/local/bin/docker", "image", "inspect", missingImage).Run() == nil {
					t.Fatal("missing-image sentinel unexpectedly exists")
				}
				wrapper := filepath.Join(a.root, "private/missing-image-docker")
				script := "#!/bin/bash\nif [[ $1 == create ]]; then shift; args=(); for arg in \"$@\"; do if [[ $arg == " + shellLFPQuote(rt.LFPTaskImage) + " ]]; then arg=" + shellLFPQuote(missingImage) + "; fi; args+=(\"$arg\"); done; exec /usr/local/bin/docker create --pull=never \"${args[@]}\" 2>" + shellLFPQuote(filepath.Join(a.root, "private/missing-image-error")) + "; fi\nexec /usr/local/bin/docker \"$@\"\n"
				if e := os.WriteFile(wrapper, []byte(script), 0700); e != nil {
					t.Fatal(e)
				}
				execution["docker"] = wrapper
			}
			b, _ = json.Marshal(config)
			os.WriteFile(a.config, b, 0600)
			a.provider.mu.Lock()
			a.provider.plans["MISSING_BOUNDARY"] = nil
			a.provider.mu.Unlock()
			a.start()
			id := a.begin("MISSING_BOUNDARY", "")
			var r rt.LFPExecutionRecord
			if mode == "missing_image" {
				r = a.wait(id, "contained")
				if !r.Unknown || r.Model.State != "absent_verified" {
					t.Fatal("failed image creation misclassified")
				}
			} else {
				for i := 0; i < 100; i++ {
					r = a.record(id)
					if r.State == "unknown" {
						break
					}
					time.Sleep(100 * time.Millisecond)
				}
				if !r.Unknown || r.Contained {
					t.Fatal("daemon absence was treated as containment")
				}
			}
			a.provider.mu.Lock()
			count := len(a.provider.calls)
			a.provider.mu.Unlock()
			if count != 0 {
				t.Fatal("boundary failure reached provider")
			}
			// Restore only the test's executable configuration. Recovery may then query
			// the real daemon for the original intent, but never retries the submission.
			a.shutdown(false)
			execution["docker"] = "/usr/local/bin/docker"
			b, _ = json.Marshal(config)
			os.WriteFile(a.config, b, 0600)
			a.start()
			final := a.wait(id, "contained")
			if !final.Unknown || !final.Contained {
				t.Fatal("missing boundary recovery")
			}
			var daemonDiagnostic string
			if mode == "missing_image" {
				data, err := os.ReadFile(filepath.Join(a.root, "private/missing-image-error"))
				if err != nil || !strings.Contains(string(data), "No such image") {
					t.Fatal("real missing-image daemon evidence", err, string(data))
				}
				daemonDiagnostic = string(data)
			}
			lfpEvidence(t, a.out, "application-"+mode, map[string]any{"daemon_diagnostic": daemonDiagnostic, "real_daemon_missing_image": mode == "missing_image", "failure": r, "final": final, "provider_calls": count, "failure_injection": mode, "missing_image_is_injected_not_shared_image_deletion": mode == "missing_image", "real_model_calls": 0})
		})
	}
}
