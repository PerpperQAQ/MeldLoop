package httpapi

import (
	"agentflow/internal/repo"
	"encoding/json"
	"github.com/google/uuid"
	"testing"
)

func TestLFP05EventBoundChecks(t *testing.T) {
	f := newPMFixture(t)
	page := f.mutation("A", "/projects/"+f.project+"/issues", map[string]any{"title": "预约页面"}, 200, "").ResultID
	list := func(actor, id string) []repo.PMCheckView {
		var res struct{ Data []repo.PMCheckView }
		if err := json.Unmarshal(f.get(actor, "/issues/"+id+"/checks", 200), &res); err != nil {
			t.Fatal(err)
		}
		return res.Data
	}
	detail := func(id string) repo.PMCheckView {
		var res struct{ Data repo.PMCheckView }
		if err := json.Unmarshal(f.get("A", "/issues/"+page+"/checks/"+id, 200), &res); err != nil {
			t.Fatal(err)
		}
		return res.Data
	}
	left := rule04(f, f.issue, "接口规则第一版")
	confirm04(f, left)
	right := rule04(f, page, "页面规则第一版")
	confirm04(f, right)
	if len(list("A", page)) != 0 {
		t.Fatal("independent tasks compared")
	}
	path := "/issues/" + page + "/brief"
	payload := map[string]any{"source_refs": []string{f.issue}, "acceptance": "预约接口和页面对齐"}
	key := uuid.NewString()
	op := f.mutation("A", path, payload, 200, key)
	f.mutation("A", path, payload, 200, key)
	checks := list("A", page)
	if len(checks) != 1 || checks[0].Revision != op.Revision || checks[0].EventID == "" || checks[0].TriggerKind != "brief.configure" {
		t.Fatal(checks)
	}
	if other := list("A", f.issue); len(other) != 1 || other[0].ID != checks[0].ID {
		t.Fatal(other)
	}
	next := rule04(f, f.issue, "接口规则第二版")
	if len(list("A", page)) != 1 {
		t.Fatal("draft triggered check")
	}
	confirm04(f, next)
	fresh := list("A", page)
	if len(fresh) != 2 || fresh[0].TriggerKind != "rule.confirm" {
		t.Fatal(fresh)
	}
	old := detail(checks[0].ID)
	latest := detail(fresh[0].ID)
	refs := func(v repo.PMCheckView) map[string]string {
		m := map[string]string{}
		for _, src := range v.Sources {
			m[src.ID] = src.Body
		}
		return m
	}
	if refs(old)[left] != "接口规则第一版" || refs(old)[right] != "页面规则第一版" || refs(latest)[next] != "接口规则第二版" || refs(latest)[right] != "页面规则第一版" {
		t.Fatal("wrong bound versions")
	}
	f.grant("A", "B", page, "task.read")
	f.grant("A", "B", f.project, "coordination.review")
	g := f.grant("A", "B", f.issue, "task.read")
	if len(list("B", page)) != 2 {
		t.Fatal("missing authorized read")
	}
	f.mutation("A", "/grants/"+g.ResultID+"/revoke", map[string]any{}, 200, "")
	if len(list("B", page)) != 0 {
		t.Fatal("revoked source leaked in list")
	}
	f.get("B", "/issues/"+page+"/checks/"+old.ID, 404)
}

func TestLFP05CoordinationBatchStopsAfterUncertainAttempt(t *testing.T) {
	f := newPMFixture(t)
	slot := f.config.CredentialSlots["A-slot"]
	slot.Reference = repo.PMAnalysisCredential
	f.config.CredentialSlots["flash"] = slot
	web := f.mutation("A", "/projects/"+f.project+"/issues", map[string]any{"title": "页面"}, 200, "").ResultID
	conn := f.mutation("A", "/connections", map[string]any{"project_id": f.project, "credential_slot": "flash", "kind": "coordination", "name": "Flash"}, 200, "").ResultID
	b := repo.PMAnalysisBatch{ID: "test", Project: f.project, Connection: conn, Issues: [2]string{f.issue, web}, RuleNames: []string{"duration"}, FloorRevision: f.revision(), Limit: 2}
	confirm04(f, rule04(f, f.issue, "API1"))
	confirm04(f, rule04(f, web, "WEB1"))
	f.mutation("A", "/issues/"+web+"/brief", map[string]any{"source_refs": []string{f.issue}}, 200, "")
	choice, err := f.s.PMRepo.ClaimAnalysis(b)
	if err != nil || choice == nil || len(choice.Sources) != 2 {
		t.Fatal(choice, err)
	}
	if again, err := f.s.PMRepo.ClaimAnalysis(b); err != nil || again != nil {
		t.Fatal("resubmitted an unresolved request", again, err)
	}
	if err := f.s.PMRepo.FinishAnalysis(b, choice.ID, "unknown", "unknown", ""); err != nil {
		t.Fatal(err)
	}
	confirm04(f, rule04(f, f.issue, "API2"))
	if again, err := f.s.PMRepo.ClaimAnalysis(b); err != nil || again != nil {
		t.Fatal("batch continued after unknown", again, err)
	}
}
