package httpapi

import (
	rt "agentflow/internal/runtime"
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type lfp03TaskReply struct {
	IssueID      string              `json:"issue_id"`
	ConnectionID string              `json:"connection_id"`
	Revision     uint64              `json:"revision"`
	Commands     []rt.LFPTaskCommand `json:"commands"`
	Execution    *struct {
		ID         string                `json:"id"`
		State      string                `json:"state"`
		ThreadID   string                `json:"thread_id"`
		SubjectID  string                `json:"subject_id"`
		Contained  bool                  `json:"contained"`
		Generation uint64                `json:"generation"`
		Turns      []rt.LFPExecutionTurn `json:"turns"`
	} `json:"execution"`
}

func (a *lfpApplication) task03(actor, issue string) lfp03TaskReply {
	a.t.Helper()
	code, b := a.request(actor, "GET", "/issues/"+issue+"/execution-task", nil, nil)
	if code != 200 {
		a.t.Fatal(code, string(b))
	}
	var r struct {
		Data lfp03TaskReply `json:"data"`
	}
	if e := json.Unmarshal(b, &r); e != nil {
		a.t.Fatal(e)
	}
	return r.Data
}
func (a *lfpApplication) enqueue03(actor, issue, text, takeover string) string {
	a.t.Helper()
	v := a.task03(actor, issue)
	code, b := a.request(actor, "POST", "/issues/"+issue+"/execution-commands", map[string]any{"expected_task_revision": v.Revision, "connection_id": a.conn, "text": text, "takeover_from": takeover}, map[string]string{"Idempotency-Key": uuid.NewString()})
	if code != 200 {
		a.t.Fatal(code, string(b))
	}
	var r struct {
		Data rt.LFPTaskCommand `json:"data"`
	}
	json.Unmarshal(b, &r)
	return r.Data.ID
}
func (a *lfpApplication) wait03(actor, issue, command, state string, pendingRounds ...int) lfp03TaskReply {
	a.t.Helper()
	// This observes completion, not the stop SLA. Include native startup and
	// every explicitly queued round ahead of this command; each round retains
	// its configured production deadline. The stop assertions remain five seconds.
	rounds := 1
	if len(pendingRounds) == 1 {
		rounds = pendingRounds[0]
	}
	if len(pendingRounds) > 1 || rounds < 1 || rounds > 3 {
		a.t.Fatal("invalid fixture queue observation bound")
	}
	budget := time.Duration(rounds) * lfpApplicationCompletionBudget
	for deadline := time.Now().Add(budget); time.Now().Before(deadline); {
		v := a.task03(actor, issue)
		for _, c := range v.Commands {
			if c.ID == command {
				if c.State == state {
					return v
				}
				if c.State == "unknown" || c.State == "denied" {
					a.t.Fatalf("command failed: %+v", c)
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	a.t.Fatal("command not settled", a.task03(actor, issue))
	return lfp03TaskReply{}
}
func (a *lfpApplication) batch03(issues []string) *rt.LFPBatchLedger {
	return a.batch03Model(issues, "gpt-5.2")
}
func (a *lfpApplication) batch03Model(issues []string, model string, gitSeed ...bool) *rt.LFPBatchLedger {
	return a.batchWithCapacity(issues, model, 0, gitSeed...)
}
func (a *lfpApplication) batchWithCapacity(issues []string, model string, capacity int, gitSeed ...bool) *rt.LFPBatchLedger {
	a.t.Helper()
	a.shutdown(false)
	var config map[string]json.RawMessage
	b, e := os.ReadFile(a.config)
	if e != nil || json.Unmarshal(b, &config) != nil {
		a.t.Fatal(e)
	}
	var execution rt.LFPExecutionConfig
	json.Unmarshal(config["execution_candidate"], &execution)
	dir := filepath.Join(a.root, "batch")
	spec := rt.LFPBatchSpec{MaxActiveTasks: capacity, ID: "LF03-LOCAL-FIXTURE", Authorization: "deterministic substitute only", Total: rt.LFPBatchLimit{Rounds: 12, Requests: 96}, Participants: map[string]rt.LFPBatchLimit{"executor": {Rounds: 10, Requests: 80}, "reviewer": {Rounds: 2, Requests: 16}}, PerRoundRequests: 8, RoundSeconds: 120, ProjectID: a.f.project, IssueIDs: issues, SubjectIDs: []string{a.f.actors["A"].id, a.f.actors["B"].id}, ConnectionID: a.conn, CredentialRef: "fixture-credential:never-exposed", Model: model}
	if e = rt.InitializeLFPBatch(dir, spec); e != nil {
		a.t.Fatal(e)
	}

	seedDir := filepath.Join(a.root, "seed")
	if e = os.Mkdir(seedDir, 0700); e != nil {
		a.t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(seedDir, "seed.txt"), []byte("registered-seed"), 0666); e != nil {
		a.t.Fatal(e)
	}
	if len(gitSeed) > 0 && gitSeed[0] {
		for _, args := range [][]string{{"init", "-q"}, {"add", "seed.txt"}, {"-c", "user.name=fixture", "-c", "user.email=fixture@localhost", "-c", "commit.gpgsign=false", "commit", "-qm", "registered seed"}} {
			cmd := exec.Command("git", args...)
			cmd.Dir = seedDir
			if out, err := cmd.CombinedOutput(); err != nil {
				a.t.Fatal(string(out), err)
			}
		}
	}
	digest, e := rt.LFPWorkspaceDigest(seedDir)
	if e != nil {
		a.t.Fatal(e)
	}
	execution.WorkspaceSeeds = map[string]rt.LFPWorkspaceSeed{}
	for _, issue := range issues {
		execution.WorkspaceSeeds[issue] = rt.LFPWorkspaceSeed{Directory: seedDir, Digest: digest}
	}
	execution.Batch = &rt.LFPBatchConfig{Directory: dir, ID: spec.ID, Participant: "executor"}
	p := execution.Providers[spec.CredentialRef]
	p.MaxRequests = 8
	p.Model = model
	execution.Providers[spec.CredentialRef] = p
	config["execution_candidate"], _ = json.Marshal(execution)
	b, _ = json.Marshal(config)
	if e = os.WriteFile(a.config, b, 0600); e != nil {
		a.t.Fatal(e)
	}
	ledger, e := rt.OpenLFPBatch(dir, spec.ID)
	if e != nil {
		a.t.Fatal(e)
	}
	a.start()
	return ledger
}
func (a *lfpApplication) stopTask03(actor, issue string) {
	a.t.Helper()
	start := time.Now()
	code, b := a.request(actor, "POST", "/issues/"+issue+"/execution-stop", map[string]any{}, nil)
	if code != 200 {
		a.t.Fatal(code, string(b))
	}
	if time.Since(start) > 5*time.Second {
		a.t.Fatal("task stop exceeded 5 seconds")
	}
}

func TestLFP03ApplicationCurrentModelTools(t *testing.T) {
	a := newLFPApplication(t)
	ledger := a.batch03Model([]string{a.f.issue}, "gpt-6-astra")
	a.provider.mu.Lock()
	a.provider.plans["CURRENT_MODEL_ALLOWED"] = []lfpApplicationStep{{"meldloop_exec", map[string]any{"command": "printf current-model > current-model.txt", "yield_ms": 500}}}
	a.provider.plans["CURRENT_MODEL_DENIED"] = []lfpApplicationStep{{"exec_command", map[string]any{"cmd": "printf bypass > bypass.txt"}}}
	a.provider.mu.Unlock()
	id := a.enqueue03("A", a.f.issue, "CURRENT_MODEL_ALLOWED", "")
	v := a.wait03("A", a.f.issue, id, "completed")
	workspace := filepath.Join(a.root, "controller", "tools", "workspaces", v.Execution.ID)
	data, err := os.ReadFile(filepath.Join(workspace, "current-model.txt"))
	if err != nil || string(data) != "current-model" {
		t.Fatal("registered tool did not execute", err)
	}
	a.provider.mu.Lock()
	allowedCalls := append([]map[string]any(nil), a.provider.calls...)
	a.provider.mu.Unlock()
	if len(allowedCalls) < 2 {
		t.Fatal("missing request and tool result")
	}
	var advertised []string
	for _, call := range allowedCalls {
		tools, _ := call["tools"].([]any)
		advertised = nil
		for _, value := range tools {
			tool := value.(map[string]any)
			if tool["type"] != "function" || tool["parameters"] == nil {
				t.Fatal("invalid direct tool declaration", tool)
			}
			advertised = append(advertised, tool["name"].(string))
		}
		if strings.Join(advertised, ",") != "meldloop_exec,meldloop_apply_patch,meldloop_write_stdin" {
			t.Fatal("unexpected provider tool list", advertised)
		}
		for _, item := range call["outputs"].([]any) {
			if item.(map[string]any)["type"] == "additional_tools" {
				t.Fatal("native tool manifest leaked to provider")
			}
		}
	}
	id = a.enqueue03("A", a.f.issue, "CURRENT_MODEL_DENIED", "")
	v = a.wait03("A", a.f.issue, id, "completed")
	a.provider.mu.Lock()
	calls, _ := json.Marshal(a.provider.calls)
	a.provider.mu.Unlock()
	if !bytes.Contains(bytes.ToLower(calls), []byte("unknown tool")) && !bytes.Contains(bytes.ToLower(calls), []byte("unsupported")) && !bytes.Contains(bytes.ToLower(calls), []byte("not found")) {
		t.Fatal("missing native tool rejection receipt")
	}
	a.stopTask03("A", a.f.issue)
	v = a.task03("A", a.f.issue)
	if !v.Execution.Contained {
		t.Fatal("unregistered call not contained")
	}
	if _, err = os.Stat(filepath.Join(workspace, "bypass.txt")); !os.IsNotExist(err) {
		t.Fatal("unregistered tool wrote workspace")
	}
	snap, err := ledger.Snapshot()
	if err != nil || len(snap.Rounds) != 2 {
		t.Fatal("failed round not charged", err)
	}
	lfpEvidence(t, a.out, "current-model-tools", map[string]any{"advertised_tools": advertised, "registered_write": string(data), "denied_execution": v, "batch": snap})
}
func TestLFP03ApplicationQueueLifecycle(t *testing.T) {
	a := newLFPApplication(t)
	second := a.f.mutation("A", "/projects/"+a.f.project+"/issues", map[string]any{"title": "Second execution task"}, 200, "").ResultID
	ledger := a.batch03([]string{a.f.issue, second})
	a.provider.mu.Lock()
	for _, marker := range []string{"QUEUE_FIRST", "QUEUE_CONTINUE", "QUEUE_SECOND_TASK", "QUEUE_RESTART"} {
		a.provider.plans[marker] = []lfpApplicationStep{{"meldloop_exec", map[string]any{"command": fmt.Sprintf("test $(cat seed.txt) = registered-seed; printf '%s\\n' >> task.txt; cat task.txt", marker), "yield_ms": 500}}}
	}
	a.provider.mu.Unlock()
	one := a.enqueue03("A", a.f.issue, "QUEUE_FIRST", "")
	two := a.enqueue03("A", a.f.issue, "QUEUE_CONTINUE", "")
	three := a.enqueue03("A", second, "QUEUE_SECOND_TASK", "")
	first := a.wait03("A", a.f.issue, two, "completed", 3)
	other := a.wait03("A", second, three, "completed")
	if len(first.Execution.Turns) != 2 {
		t.Fatal("queued continuation lost", one)
	}
	previousThread := first.Execution.ThreadID
	a.stopTask03("A", second)
	a.shutdown(false)
	a.start()
	before, e := ledger.Snapshot()
	if e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 3; i++ {
		a.task03("A", a.f.issue)
	}
	after, e := ledger.Snapshot()
	if e != nil || len(after.Rounds) != len(before.Rounds) {
		t.Fatal("readback caused inference")
	}
	four := a.enqueue03("A", a.f.issue, "QUEUE_RESTART", "")
	resumed := a.wait03("A", a.f.issue, four, "completed")
	if resumed.Execution.ThreadID != previousThread || resumed.Execution.Generation != first.Execution.Generation+1 {
		t.Fatal("long task binding lost")
	}
	a.stopTask03("A", a.f.issue)
	data, e := os.ReadFile(filepath.Join(a.root, "controller/tools/workspaces", resumed.Execution.ID, "task.txt"))
	if e != nil || string(data) != "QUEUE_FIRST\nQUEUE_CONTINUE\nQUEUE_RESTART\n" {
		t.Fatal(string(data), e)
	}
	snapshot, e := ledger.Snapshot()
	if e != nil || len(snapshot.Rounds) != 4 || snapshot.Remaining("reviewer") != (rt.LFPBatchLimit{Rounds: 2, Requests: 16}) {
		t.Fatal("batch attribution/retained share", e)
	}
	lfpEvidence(t, a.out, "lfp03-queue-lifecycle", map[string]any{"first": first, "second_task": other, "resumed": resumed, "batch": snapshot, "real_model_calls": 0})
}
func TestLFP03ApplicationQueueHandoff(t *testing.T) {
	a := newLFPApplication(t)
	ledger := a.batch03([]string{a.f.issue})
	a.provider.mu.Lock()
	a.provider.plans["QUEUE_OWNER_A"] = []lfpApplicationStep{{"meldloop_exec", map[string]any{"command": "printf A > owner.txt", "yield_ms": 500}}}
	a.provider.plans["QUEUE_OWNER_B"] = []lfpApplicationStep{{"meldloop_exec", map[string]any{"command": "printf B >> owner.txt; test $(cat owner.txt) = AB", "yield_ms": 500}}}
	a.provider.mu.Unlock()
	firstID := a.enqueue03("A", a.f.issue, "QUEUE_OWNER_A", "")
	first := a.wait03("A", a.f.issue, firstID, "completed")
	a.stopTask03("A", a.f.issue)
	for _, cap := range []string{"task.read", "task.execute", "task.stop"} {
		a.f.grant("A", "B", a.f.issue, cap)
	}
	a.f.mutation("A", "/connections/"+a.conn+"/grants", map[string]any{"subject_id": a.f.actors["B"].id, "purpose": "execution"}, 200, "")
	code, b := a.request("B", "GET", "/issues/"+a.f.issue+"/execution-task", nil, nil)
	if code != 403 {
		t.Fatal("history leaked", code, string(b))
	}
	a.f.grant("A", "B", a.f.issue, "history.read")
	view := a.task03("B", a.f.issue)
	code, _ = a.request("B", "POST", "/issues/"+a.f.issue+"/execution-commands", map[string]any{"expected_task_revision": view.Revision, "connection_id": "wrong", "text": "QUEUE_OWNER_B", "takeover_from": first.Execution.ID}, map[string]string{"Idempotency-Key": "wrong-connection"})
	if code == 200 {
		t.Fatal("wrong connection accepted")
	}
	id := a.enqueue03("B", a.f.issue, "QUEUE_OWNER_B", first.Execution.ID)
	resumed := a.wait03("B", a.f.issue, id, "completed")
	if resumed.Execution.ThreadID != first.Execution.ThreadID || resumed.Execution.SubjectID != a.f.actors["B"].id {
		t.Fatal("handoff identity mismatch")
	}
	a.stopTask03("B", a.f.issue)
	data, e := os.ReadFile(filepath.Join(a.root, "controller/tools/workspaces", resumed.Execution.ID, "owner.txt"))
	if e != nil || string(data) != "AB" {
		t.Fatal(string(data), e)
	}
	snapshot, e := ledger.Snapshot()
	if e != nil || len(snapshot.Rounds) != 2 || snapshot.Rounds[1].Scope.SubjectID != a.f.actors["B"].id {
		t.Fatal("handoff ledger mismatch", e)
	}
	lfpEvidence(t, a.out, "lfp03-queue-handoff", map[string]any{"first": first, "resumed": resumed, "batch": snapshot, "real_model_calls": 0})
}

func TestLFP03ApplicationUnknownBudgetReadback(t *testing.T) {
	a := newLFPApplication(t)
	ledger := a.batch03([]string{a.f.issue})
	a.shutdown(false)
	raw, e := os.ReadFile(a.config)
	if e != nil {
		t.Fatal(e)
	}
	var config map[string]json.RawMessage
	json.Unmarshal(raw, &config)
	var execution rt.LFPExecutionConfig
	json.Unmarshal(config["execution_candidate"], &execution)
	execution.TurnTimeoutSeconds = 1
	config["execution_candidate"], _ = json.Marshal(execution)
	raw, _ = json.Marshal(config)
	if e = os.WriteFile(a.config, raw, 0600); e != nil {
		t.Fatal(e)
	}
	a.start()
	a.provider.mu.Lock()
	a.provider.delay = 2 * time.Second
	a.provider.plans["UNKNOWN_BUDGET"] = []lfpApplicationStep{}
	a.provider.mu.Unlock()
	id := a.enqueue03("A", a.f.issue, "UNKNOWN_BUDGET", "")
	var unknown lfp03TaskReply
	// Enqueue includes native startup before the one-second test turn begins.
	// Local process stopping is separately checked against the five-second SLA.
	budget := lfpApplicationStartupBudget + time.Duration(execution.TurnTimeoutSeconds)*time.Second + 6*time.Second
	for deadline := time.Now().Add(budget); time.Now().Before(deadline); {
		unknown = a.task03("A", a.f.issue)
		if unknown.Execution != nil && unknown.Execution.Contained && len(unknown.Commands) == 1 && unknown.Commands[0].State == "unknown" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if unknown.Execution == nil || !unknown.Execution.Contained || len(unknown.Commands) != 1 || unknown.Commands[0].State != "unknown" {
		t.Fatal("unknown execution not contained", id)
	}
	a.shutdown(false)
	a.start()
	code, body := a.request("A", "POST", "/issues/"+a.f.issue+"/execution-reconcile", map[string]any{}, nil)
	if code == 200 {
		t.Fatal("unknown provider response incorrectly resolved", string(body))
	}
	view := a.task03("A", a.f.issue)
	code, _ = a.request("A", "POST", "/issues/"+a.f.issue+"/execution-commands", map[string]any{"expected_task_revision": view.Revision, "connection_id": a.conn, "text": "MUST_NOT_SEND", "takeover_from": ""}, map[string]string{"Idempotency-Key": "blocked-after-restart"})
	if code == 200 {
		t.Fatal("unknown budget allowed next request")
	}
	snapshot, e := ledger.Snapshot()
	if e != nil || len(snapshot.Rounds) != 1 || len(snapshot.Rounds[0].Requests) != 1 || snapshot.Rounds[0].State != "unknown" || snapshot.Rounds[0].Requests[0].State != "unknown" {
		t.Fatal("unknown charge lost", e)
	}
	a.provider.mu.Lock()
	calls := len(a.provider.calls)
	a.provider.mu.Unlock()
	if calls != 1 {
		t.Fatal("provider retried", calls)
	}
	lfpEvidence(t, a.out, "lfp03-unknown-budget", map[string]any{"view": view, "batch": snapshot, "reconcile_status": code, "provider_calls": calls, "real_model_calls": 0})
}

func TestLFP03ApplicationDependentQueue(t *testing.T) {
	for _, completes := range []bool{false, true} {
		t.Run(fmt.Sprintf("predecessor_completed_%t", completes), func(t *testing.T) {
			a := newLFPApplication(t)
			web := a.f.mutation("A", "/projects/"+a.f.project+"/issues", map[string]any{"title": "Page task"}, 200, "").ResultID
			ledger := a.batch03Model([]string{a.f.issue, web}, "gpt-6-astra")
			webSteps := []lfpApplicationStep{{"meldloop_exec", map[string]any{"command": "cat seed.txt", "timeout_ms": 1}}}
			if completes {
				webSteps = []lfpApplicationStep{
					{"meldloop_exec", map[string]any{"command": "touch rejected-call", "max_output_chars": 18000}},
					{"meldloop_exec", map[string]any{"command": "test ! -e rejected-call && cat seed.txt && printf page > result.txt", "yield_ms": 500}},
				}
			}
			a.provider.mu.Lock()
			a.provider.plans["ORIGINAL_API"] = []lfpApplicationStep{{"meldloop_exec", map[string]any{"command": "printf original > api.txt", "yield_ms": 500}}}
			a.provider.plans["PAGE_ROUND"] = webSteps
			a.provider.plans["RESUME_API"] = []lfpApplicationStep{{"meldloop_exec", map[string]any{"command": "test \"$(cat api.txt)\" = original && printf continued >> api.txt", "yield_ms": 500}}}
			a.provider.mu.Unlock()
			firstID := a.enqueue03("A", a.f.issue, "ORIGINAL_API", "")
			first := a.wait03("A", a.f.issue, firstID, "completed")
			pageID := a.enqueue03("A", web, "PAGE_ROUND", "")
			a.wait03("A", web, pageID, "running")
			nextID := a.enqueue03("A", a.f.issue, "RESUME_API", "")
			queued := a.task03("A", a.f.issue)
			last := queued.Commands[len(queued.Commands)-1]
			if last.ID != nextID || last.State != "queued" || last.WaitForCommandID != pageID {
				t.Fatal("queue dependency missing", last)
			}
			if completes {
				page := a.wait03("A", web, pageID, "completed")
				api := a.wait03("A", a.f.issue, nextID, "completed")
				path := filepath.Join(a.root, "controller", "tools", "workspaces")
				content, err := os.ReadFile(filepath.Join(path, api.Execution.ID, "api.txt"))
				if err != nil || string(content) != "originalcontinued" || first.Execution.ThreadID != api.Execution.ThreadID ||
					api.Execution.Generation != first.Execution.Generation+1 {
					t.Fatal("original thread or workspace lost", string(content), err)
				}
				content, err = os.ReadFile(filepath.Join(path, page.Execution.ID, "result.txt"))
				if err != nil || string(content) != "page" {
					t.Fatal("correction did not execute", string(content), err)
				}
				snap, err := ledger.Snapshot()
				if err != nil || len(snap.Rounds) != 3 || snap.Rounds[2].ReservedAt.Before(page.Commands[0].UpdatedAt) {
					t.Fatal("rounds out of order", err)
				}
				a.provider.mu.Lock()
				calls, _ := json.Marshal(a.provider.calls)
				a.provider.mu.Unlock()
				if !bytes.Contains(calls, []byte("Remove that field")) {
					t.Fatal("correction receipt missing from provider input")
				}
				a.stopTask03("A", a.f.issue)
				lfpEvidence(t, a.out, "dependent-queue-success", map[string]any{"page": page, "resumed": api, "rounds": len(snap.Rounds)})
				return
			}
			a.wait03("A", web, pageID, "stopped")
			a.shutdown(false)
			a.start()
			time.Sleep(time.Second) // Observe several scheduler ticks after recovery.
			held := a.task03("A", a.f.issue)
			last = held.Commands[len(held.Commands)-1]
			snap, err := ledger.Snapshot()
			if err != nil || len(snap.Rounds) != 2 || last.State != "queued" || last.WaitForCommandID != pageID || last.ExecutionID != "" {
				t.Fatal("unsuccessful predecessor released work", last, err)
			}
			code, body := a.request("A", "POST", "/issues/"+a.f.issue+"/execution-commands/"+nextID+"/cancel", map[string]any{"expected_task_revision": held.Revision}, nil)
			if code != 200 || a.task03("A", a.f.issue).Commands[1].State != "cancelled" {
				t.Fatal(code, string(body))
			}
			lfpEvidence(t, a.out, "dependent-queue-held", map[string]any{"held": held, "rounds": len(snap.Rounds)})
		})
	}
}
