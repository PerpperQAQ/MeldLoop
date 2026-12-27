package httpapi

import (
	"agentflow/internal/repo"
	"encoding/json"
	"github.com/google/uuid"
	"testing"
)

func TestLFP06DecisionWaiverAndVersionFence(t *testing.T) {
	f := newPMFixture(t)
	web := f.mutation("A", "/projects/"+f.project+"/issues", map[string]any{"title": "页面"}, 200, "").ResultID
	f.mutation("A", "/issues/"+web+"/brief", map[string]any{"source_refs": []string{f.issue}}, 200, "")
	api := rule04(f, f.issue, `{"format":"coord-fact-v1","kind":"wire_unit","object":"booking","field":"duration","domain":"booking","window":"v1","role":"producer","wire_unit":"seconds"}`)
	confirm04(f, api)
	confirm04(f, rule04(f, web, `{"format":"coord-fact-v1","kind":"wire_unit","object":"booking","field":"duration","domain":"booking","window":"v1","role":"consumer","wire_unit":"minutes"}`))
	f.grant("A", "B", web, "task.read")
	other := f.grant("A", "B", f.issue, "task.read")
	f.grant("A", "B", web, "task.execute")
	var records struct{ Data []repo.PMCheckView }
	json.Unmarshal(f.get("A", "/issues/"+web+"/checks", 200), &records)
	var plans struct{ Data []repo.PMDecisionView }
	read := func() {
		t.Helper()
		if err := json.Unmarshal(f.get("B", "/issues/"+web+"/impact-plans", 200), &plans); err != nil {
			t.Fatal(err)
		}
	}
	path := "/checks/" + records.Data[0].ID + "/decisions"
	body := map[string]any{"owners": map[string]string{f.issue: f.actors["A"].id, web: f.actors["B"].id}, "checks": map[string]string{f.issue: "api", web: "web"}, "text": "传输秒，展示分钟，换算一次", "candidate_ref": api}
	key := uuid.NewString()
	op := f.mutation("A", path, body, 200, key)
	if again := f.mutation("A", path, body, 200, key); again.ID != op.ID {
		t.Fatal("duplicate decision")
	}
	delete(body, "expected_revision")
	f.mutation("A", path, body, 409, "")
	read()
	if len(plans.Data) != 1 || len(plans.Data[0].Items) != 2 {
		t.Fatal(plans)
	}
	var id string
	for _, i := range plans.Data[0].Items {
		if i.IssueID == web {
			id = i.ID
		}
	}
	step := func(actor, act string, status int) {
		f.mutation(actor, "/impact-items/"+id, map[string]any{"decision": act, "text": "本版理由"}, status, "")
	}
	step("B", "acknowledge", 200)
	step("B", "request_waiver", 200)
	f.grant("A", "B", f.project, "project.read")
	f.grant("A", "B", f.project, "coordination.review")
	f.grant("A", "B", f.project, "rule.decide")
	step("B", "approve_waiver", 409)
	step("A", "reject_waiver", 200)
	step("B", "request_waiver", 200)
	step("A", "approve_waiver", 200)
	read()
	if plans.Data[0].State != "adapting" {
		t.Fatal("one exempted item completed the plan")
	}
	confirm04(f, rule04(f, f.issue, "新修订"))
	read()
	if plans.Data[0].State != "needs_recheck" {
		t.Fatal("old waiver applied to new sources")
	}
	f.mutation("A", "/grants/"+other.ResultID+"/revoke", map[string]any{}, 200, "")
	read()
	if len(plans.Data) != 0 {
		t.Fatal("decision exposed revoked source")
	}
}
