package httpapi

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"agentflow/internal/domain"
	"github.com/google/uuid"
)

func rule04(f *pmFixture, scope, text string) string {
	f.t.Helper()
	return f.mutation("A", "/projects/"+f.project+"/rules", map[string]any{"name": "duration", "text": text, "resource": scope}, 200, "").ResultID
}
func confirm04(f *pmFixture, id string) {
	f.t.Helper()
	f.mutation("A", "/rules/"+id+"/confirm", map[string]any{"candidate_ref": id}, 200, "")
}
func TestLFP04VersionsScopesAndMissing(t *testing.T) {
	f := newPMFixture(t)
	web := f.mutation("A", "/projects/"+f.project+"/issues", map[string]any{"title": "BOOKING_PAGE"}, 200, "").ResultID
	v1 := rule04(f, f.issue, "OLD_UNIT")
	preview := func(actor, issue string) domain.PMContextPlan {
		var res struct{ Data domain.PMContextPlan }
		if err := json.Unmarshal(f.get(actor, "/issues/"+issue+"/context", 200), &res); err != nil {
			t.Fatal(err)
		}
		return res.Data
	}
	if p := preview("A", f.issue); len(p.Input.Rules) != 0 || len(p.Input.Missing) == 0 {
		t.Fatal("unconfirmed rule or missing fields")
	}
	confirm04(f, v1)
	old := f.mutation("A", "/issues/"+f.issue+"/contexts", map[string]any{}, 200, "").ResultID
	v2 := rule04(f, f.issue, "CURRENT_SECONDS")
	rival := rule04(f, f.issue, "RIVAL_SECONDS")
	confirm04(f, v2)
	f.mutation("A", "/rules/"+rival+"/confirm", map[string]any{"candidate_ref": rival}, 409, "")
	if raw := f.get("A", "/issues/"+f.issue+"/contexts/"+old, 200); !bytes.Contains(raw, []byte("OLD_UNIT")) {
		t.Fatal("lost original rule version")
	}
	confirm04(f, rule04(f, web, "DISPLAY_MINUTES"))
	shared := rule04(f, f.project, "PROJECT_CONTRACT")
	confirm04(f, shared)
	f.mutation("A", "/issues/"+f.issue+"/brief", map[string]any{"acceptance": "duration integer", "source_refs": []string{web}}, 200, "")
	p := preview("A", f.issue)
	if len(p.Input.Rules) != 2 || len(p.Input.Sources) != 1 || p.Input.Acceptance != "duration integer" {
		t.Fatal(p)
	}
	raw, _ := json.Marshal(p)
	if bytes.Contains(raw, []byte("OLD_UNIT")) || bytes.Contains(raw, []byte("DISPLAY_MINUTES")) || !bytes.Contains(raw, []byte("CURRENT_SECONDS")) {
		t.Fatal("wrong scope/version")
	}
	if page := preview("A", web); len(page.Input.Rules) != 2 {
		t.Fatal("web rules")
	}
	f.grant("A", "B", f.issue, "task.read")
	restricted := preview("B", f.issue)
	if len(restricted.Input.Sources) != 0 || restricted.Input.Missing[0] != "dependency_unavailable" {
		t.Fatal("unreadable dependency disclosed")
	}
	f.mutation("B", "/issues/"+f.issue+"/contexts", map[string]any{"source_refs": []string{web}}, 404, "")
	f.mutation("B", "/rules/"+rival+"/confirm", map[string]any{"candidate_ref": rival}, 404, "")
}

func TestLFP04NativeLoadAndStaleQueue(t *testing.T) {
	a := newLFPApplication(t)
	f := a.f
	second := f.mutation("A", "/projects/"+f.project+"/issues", map[string]any{"title": "BOOKING_WEB"}, 200, "").ResultID
	ledger := a.batch03Model([]string{f.issue, second}, "gpt-6-astra", true)
	confirm04(f, rule04(f, f.issue, "SUPERSEDED_SENTINEL"))
	confirm04(f, rule04(f, f.issue, "API_SECONDS_SENTINEL"))
	confirm04(f, rule04(f, second, "WEB_MINUTES_SENTINEL"))
	freeze := func(issue string) domain.PMContextPlan {
		status, raw := a.request("A", "POST", "/issues/"+issue+"/contexts", map[string]any{"expected_revision": f.revision()}, map[string]string{"Idempotency-Key": uuid.NewString()})
		var op struct{ Data domain.PMOperation }
		if status != 200 || json.Unmarshal(raw, &op) != nil {
			t.Fatal(status, string(raw))
		}
		status, raw = a.request("A", "GET", "/issues/"+issue+"/contexts/"+op.Data.ResultID, nil, nil)
		var v struct{ Data domain.PMContextPlan }
		if status != 200 || json.Unmarshal(raw, &v) != nil || v.Data.Input.BaseCommit == nil {
			t.Fatal("expected frozen Git commit", status, string(raw))
		}
		previewStatus, current := a.request("A", "GET", "/issues/"+issue+"/context", nil, nil)
		var preview struct{ Data domain.PMContextPlan }
		if previewStatus != 200 || json.Unmarshal(current, &preview) != nil || preview.Data.InputHash != v.Data.InputHash {
			t.Fatal("preview and frozen Git context disagree")
		}
		return v.Data
	}
	enqueue := func(issue, id, text string) string {
		view := a.task03("A", issue)
		c, b := a.request("A", "POST", "/issues/"+issue+"/execution-commands", map[string]any{"expected_task_revision": view.Revision, "connection_id": a.conn, "text": text, "context_id": id}, map[string]string{"Idempotency-Key": uuid.NewString()})
		if c != 200 {
			t.Fatal(c, string(b))
		}
		var v struct{ Data struct{ ID string } }
		json.Unmarshal(b, &v)
		return v.Data.ID
	}
	api, web := freeze(f.issue), freeze(second)
	a.provider.mu.Lock()
	a.provider.plans["LOAD_API"] = nil
	a.provider.plans["LOAD_WEB"] = nil
	a.provider.delay = 3 * time.Second
	a.provider.mu.Unlock()
	first := enqueue(f.issue, api.ID, "LOAD_API")
	id := enqueue(second, web.ID, "LOAD_WEB")
	confirm04(f, rule04(f, second, "WEB_CURRENT_SENTINEL"))
	a.wait03("A", f.issue, first, "completed")
	a.wait03("A", second, id, "denied")
	snap, err := ledger.Snapshot()
	if err != nil || len(snap.Rounds) != 1 {
		t.Fatal("stale command consumed a round", err)
	}
	latest := freeze(second)
	secondRun := enqueue(second, latest.ID, "LOAD_WEB")
	a.wait03("A", second, secondRun, "completed")
	for _, test := range []struct {
		issue, id string
		plan      domain.PMContextPlan
	}{{f.issue, first, api}, {second, secondRun, latest}} {
		v := a.task03("A", test.issue)
		r := a.record(v.Execution.ID)
		turn := r.Turns[len(r.Turns)-1]
		if turn.Key != test.id || turn.ID == "" || turn.ContextID != test.plan.ID || turn.LoadedHash != test.plan.InputHash || turn.SentInputHash == "" {
			t.Fatal("native receipt mismatch")
		}
	}
	a.provider.mu.Lock()
	defer a.provider.mu.Unlock()
	if len(a.provider.calls) != 2 {
		t.Fatal("expected exactly two model requests", len(a.provider.calls))
	}
	for i, plan := range []domain.PMContextPlan{api, latest} {
		payload, _ := json.Marshal(a.provider.calls[i]["outputs"])
		if !bytes.Contains(payload, []byte(plan.InputHash)) || bytes.Contains(payload, []byte("SUPERSEDED_SENTINEL")) || bytes.Contains(payload, []byte("WEB_MINUTES_SENTINEL")) {
			t.Fatal("provider input mismatch")
		}
	}
}
