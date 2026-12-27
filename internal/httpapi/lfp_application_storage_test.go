package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	rt "agentflow/internal/runtime"
	"github.com/google/uuid"
)

// This changes only the test PM's private record directory. Existing durable
// records are retained verbatim and always restored before fixture cleanup.
func lfpBreakJournal(t *testing.T, a *lfpApplication) func() {
	t.Helper()
	path := filepath.Join(a.root, "controller/records")
	saved := path + ".fault-saved"
	if err := os.Rename(path, saved); err != nil {
		t.Fatal(err)
	}
	restored := false
	restore := func() {
		if restored {
			return
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if err := os.Rename(saved, path); err != nil {
			t.Fatal(err)
		}
		restored = true
	}
	t.Cleanup(restore)
	if err := os.WriteFile(path, []byte("private test journal fault"), 0600); err != nil {
		t.Fatal(err)
	}
	return restore
}

type lfpProcessState struct {
	Running    bool
	Pid        int
	StartedAt  time.Time
	FinishedAt time.Time
}

type lfpStopObservation struct {
	States        map[string]lfpProcessState `json:"states"`
	InitialStates map[string]lfpProcessState `json:"initial_states"`
	InitialAt     time.Time                  `json:"initial_at"`
	ObservedAt    time.Time                  `json:"observed_at"`
	Err           string                     `json:"error,omitempty"`
}

// All duration checks use one host monotonic clock. Daemon wall timestamps are
// retained for evidence, but Docker Desktop's VM is a different clock domain.
func lfpWatchObjects(t *testing.T, ids []string) <-chan lfpStopObservation {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	read := func() (map[string]lfpProcessState, error) {
		// The outer monotonic observation still rejects any stop beyond five seconds.
		// Do not cancel an otherwise valid state query prematurely at two seconds.
		query, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		args := append([]string{"inspect", "--format", "{{json .State}}"}, ids...)
		cmd := exec.CommandContext(query, "/usr/local/bin/docker", args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		data, err := cmd.Output()
		if err != nil {
			detail := stderr.String()
			if len(detail) > 4096 {
				detail = detail[:4096]
			}
			return nil, fmt.Errorf("container state query: %w; context=%v; stderr=%q", err, query.Err(), detail)
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(lines) != len(ids) {
			return nil, fmt.Errorf("incomplete container evidence")
		}
		states := map[string]lfpProcessState{}
		for i, line := range lines {
			var state lfpProcessState
			if err = json.Unmarshal([]byte(line), &state); err != nil {
				return nil, err
			}
			states[ids[i]] = state
		}
		return states, nil
	}
	initial, err := read()
	if err != nil {
		t.Fatal("initial container query", err)
	}
	for _, state := range initial {
		if !state.Running || state.Pid == 0 {
			t.Fatal("process not live before stop trigger", state)
		}
	}
	initialAt := time.Now()
	result := make(chan lfpStopObservation, 1)
	go func() {
		defer close(result)
		for {
			states, err := read()
			observed := time.Now()
			if err != nil {
				result <- lfpStopObservation{States: states, InitialStates: initial, InitialAt: initialAt, ObservedAt: observed, Err: err.Error()}
				return
			}
			stopped := true
			for _, state := range states {
				stopped = stopped && !state.Running && state.Pid == 0 && !state.FinishedAt.IsZero()
			}
			if stopped {
				result <- lfpStopObservation{States: states, InitialStates: initial, InitialAt: initialAt, ObservedAt: observed}
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()
	return result
}
func lfpAwaitObjects(t *testing.T, result <-chan lfpStopObservation, trigger time.Time) lfpStopObservation {
	t.Helper()
	var obs lfpStopObservation
	// Prefer an already captured result even when checkpoint/HTTP completion was
	// slow. The observation's timestamp, not readback time, enforces five seconds.
	select {
	case obs = <-result:
	default:
		timer := time.NewTimer(time.Until(trigger.Add(5 * time.Second)))
		defer timer.Stop()
		select {
		case obs = <-result:
		case <-timer.C:
			t.Fatal("owned processes not independently observed stopped within five seconds")
		}
	}
	elapsed := obs.ObservedAt.Sub(trigger)
	lfpEvidence(t, os.Getenv("LFP02_EVIDENCE_DIR"), "stop-observation-"+strings.ReplaceAll(t.Name(), "/", "-"), map[string]any{"observation": obs, "trigger": trigger, "elapsed_seconds": elapsed.Seconds()})
	if obs.Err != "" || len(obs.States) == 0 || elapsed < 0 || elapsed > 5*time.Second {
		t.Fatalf("invalid host monotonic stop observation: seconds=%v error=%s", elapsed, obs.Err)
	}
	return obs
}

func TestLFP02ApplicationJournalFailure(t *testing.T) {
	for _, scenario := range []string{"turn_then_stop", "revoke", "expiry", "stop_then_restart"} {
		t.Run(scenario, func(t *testing.T) {
			a := newLFPApplication(t)
			a.provider.mu.Lock()
			a.provider.plans["STORAGE_HEARTBEAT"] = []lfpApplicationStep{{"meldloop_exec", map[string]any{"command": "node -e " + shellLFPQuote(lfpHeartbeat), "yield_ms": 100, "timeout_ms": 120000}}}
			a.provider.plans["STORAGE_REJECTED"] = nil
			a.provider.plans["STORAGE_EXPLICIT_RESUME"] = []lfpApplicationStep{{"meldloop_exec", map[string]any{"command": "test -s parent && test -s child && test -s detached; printf explicit > resumed.txt", "yield_ms": 500}}}
			a.provider.mu.Unlock()
			id := a.begin("STORAGE_HEARTBEAT", "")
			before := a.wait(id, "ready")
			ws := filepath.Join(a.root, "controller/tools/workspaces", id)
			for _, name := range []string{"parent", "child", "detached"} {
				lfpWaitFile(t, filepath.Join(ws, name))
			}
			var tool rt.LFPToolContainer
			data, err := os.ReadFile(filepath.Join(a.root, "controller/tools/journal", id+".json"))
			if err != nil || json.Unmarshal(data, &tool) != nil {
				t.Fatal("tool identity", err)
			}
			a.provider.mu.Lock()
			calls := len(a.provider.calls)
			a.provider.mu.Unlock()
			observer := lfpWatchObjects(t, []string{before.Model.ID, tool.ContainerID})
			restore := lfpBreakJournal(t, a)
			trigger := time.Now()
			turnHTTP, stopHTTP := 0, 0
			switch scenario {
			case "turn_then_stop":
				turnHTTP, _ = a.request("A", "POST", "/executions/"+id+"/turns", map[string]string{"text": "STORAGE_REJECTED"}, map[string]string{"Idempotency-Key": "failed-turn"})
				if turnHTTP != 409 {
					t.Fatal("write failure accepted", turnHTTP)
				}
				restore()
				a.stop(id)
			case "revoke":
				a.f.mutation("A", "/connections/"+a.conn+"/revoke", map[string]any{}, 200, "")
			case "expiry":
				trigger = time.Now().Add(500 * time.Millisecond)
				if err := a.f.s.DB.Exec("UPDATE pm_grants SET expires_at=? WHERE subject_id=? AND resource=? AND capability=?", trigger, a.f.actors["A"].id, a.conn, "connection.use:execution").Error; err != nil {
					t.Fatal(err)
				}
			case "stop_then_restart":
				stopHTTP, _ = a.request("A", "POST", "/executions/"+id+"/stop", map[string]any{}, nil)
				if stopHTTP == 200 {
					t.Fatal("stop claimed durable completion during journal failure")
				}
			}
			observation := lfpAwaitObjects(t, observer, trigger)
			states := observation.States
			snapshot := map[string]string{}
			for _, name := range []string{"parent", "child", "detached"} {
				data, err := os.ReadFile(filepath.Join(ws, name))
				if err != nil {
					t.Fatal(err)
				}
				snapshot[name] = string(data)
			}
			time.Sleep(10 * time.Second)
			for name, want := range snapshot {
				data, err := os.ReadFile(filepath.Join(ws, name))
				if err != nil || string(data) != want {
					t.Fatal("write after storage-fault containment", name, err)
				}
			}
			var blocked domain.PMAdmission
			if scenario != "turn_then_stop" {
				blocked, err = a.f.s.PMRepo.AdmissionRecord(id)
				if err != nil || blocked.State == "isolated" || blocked.State == "terminated" {
					t.Fatal("writer released without durable checkpoint", blocked, err)
				}
				// A separately valid connection distinguishes the writer fence from a
				// revoked/expired connection denial.
				valid := a.f.connection()
				_, err = a.f.s.PMRepo.Mutate(a.f.actors["A"].id, "execution.prepare", a.f.issue, uuid.NewString(), repo.PMMutation{ExpectedRevision: lfpRevision(a.f), ConnectionID: valid}, a.f.config.CredentialSlots)
				if err == nil {
					t.Fatal("new writer admitted before journal recovery")
				}
			}
			if scenario == "stop_then_restart" {
				a.shutdown(true)
				restore()
				a.start()
			} else {
				restore()
				a.stop(id)
			}
			final := a.wait(id, "contained")
			if !final.Unknown || !final.Contained || final.Admission.State != "isolated" || len(final.Checkpoint) == 0 {
				t.Fatal("missing durable recovery", final)
			}
			a.shutdown(false)
			a.start()
			a.provider.mu.Lock()
			after := len(a.provider.calls)
			a.provider.mu.Unlock()
			if after != calls {
				t.Fatal("failed turn/provider replayed", calls, after)
			}
			if scenario == "turn_then_stop" {
				next := a.begin("STORAGE_EXPLICIT_RESUME", id)
				resumed := a.wait(next, "ready")
				if resumed.ThreadID != before.ThreadID || resumed.Admission.Generation != before.Admission.Generation+1 {
					t.Fatal("explicit recovery did not preserve thread/fence")
				}
				a.stop(next)
				data, err := os.ReadFile(filepath.Join(a.root, "controller/tools/workspaces", next, "resumed.txt"))
				if err != nil || string(data) != "explicit" {
					t.Fatal("checkpoint workspace not resumed", err)
				}
			}
			lfpEvidence(t, a.out, "application-journal-"+scenario, map[string]any{"before": before, "final": final, "turn_http": turnHTTP, "stop_http_during_fault": stopHTTP, "trigger": trigger, "processes": states, "stop_observation": observation, "stop_seconds": observation.ObservedAt.Sub(trigger).Seconds(), "writer_blocked": blocked, "provider_before": calls, "provider_after_restart": after, "no_writes_seconds": 10, "real_model_calls": 0})
		})
	}
}

func TestLFP02ApplicationStartJournalFailure(t *testing.T) {
	a := newLFPApplication(t)
	a.provider.mu.Lock()
	a.provider.plans["START_JOURNAL"] = nil
	a.provider.mu.Unlock()
	previous := a.begin("START_JOURNAL", "")
	a.wait(previous, "ready")
	a.stop(previous)
	a.provider.mu.Lock()
	calls := len(a.provider.calls)
	a.provider.mu.Unlock()
	restore := lfpBreakJournal(t, a)
	code, _ := a.request("A", "POST", "/issues/"+a.f.issue+"/executions", map[string]any{"expected_revision": a.f.revision(), "connection_id": a.conn, "text": "START_JOURNAL", "resume_from": previous}, map[string]string{"Idempotency-Key": "failed-new-admission"})
	if code != 409 {
		t.Fatal("start without durable intent accepted", code)
	}
	restore()
	active, err := a.f.s.PMRepo.ExecutionAdmissions([]string{a.f.project})
	if err != nil || len(active) != 0 {
		t.Fatal("unstarted admission retained writer", active, err)
	}
	a.shutdown(false)
	a.start()
	a.provider.mu.Lock()
	after := len(a.provider.calls)
	a.provider.mu.Unlock()
	if calls != after {
		t.Fatal("unstarted admission dispatched during recovery")
	}
	next := a.begin("START_JOURNAL", previous)
	a.wait(next, "ready")
	a.stop(next)
	lfpEvidence(t, a.out, "application-start-journal", map[string]any{"failed_http": code, "previous": previous, "explicit_next": a.record(next), "active_after_failure": active, "provider_before": calls, "provider_after_restart": after, "real_model_calls": 0})
}
