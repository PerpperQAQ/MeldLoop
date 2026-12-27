package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"bytes"
	"encoding/json"
	"github.com/google/uuid"
	"testing"
	"time"
)

func TestLFP05ReminderGateAndDelivery(t *testing.T) {
	f := newPMFixture(t)
	route := "/projects/" + f.project + "/reminder-policy"
	decide := func(kind, state string, status int) {
		f.mutation("A", route, map[string]any{"kind": kind, "decision": state, "text": "CP1 双侧依据及撤权检查"}, status, "")
	}
	for _, kind := range []string{"confirmed_rule", "explicit_interface"} {
		decide(kind, "enable", 422)
	}
	f.mutation("B", route, map[string]any{"kind": "stale_baseline", "decision": "enable", "text": "test"}, 404, "")
	syncInbox := func(actor string) repo.PMMemberInbox {
		status, raw := f.request(actor, "POST", "/api/pm/v1/projects/"+f.project+"/reminders/sync", map[string]any{}, nil)
		var rsp struct{ Data repo.PMMemberInbox }
		if status != 200 || json.Unmarshal(raw, &rsp) != nil || rsp.Data.Count != len(rsp.Data.Items) {
			t.Fatal(status, string(raw))
		}
		return rsp.Data
	}
	prepare := func(issue string) { f.mutation("B", "/issues/"+issue+"/contexts", map[string]any{}, 200, "") }
	change := func(issue, text string) { confirm04(f, rule04(f, issue, text)) }
	task := func(name string) string {
		return f.mutation("A", "/projects/"+f.project+"/issues", map[string]any{"title": name}, 200, "").ResultID
	}
	dep := task("PRIVATE_API_SOURCE")
	control := task("公开对照")
	f.grant("A", "B", f.issue, "task.read")
	f.grant("A", "B", control, "task.read")
	g := f.grant("A", "B", dep, "task.read")
	f.mutation("A", "/issues/"+f.issue+"/brief", map[string]any{"source_refs": []string{dep}}, 200, "")
	change(f.issue, "OLD")
	prepare(f.issue)
	change(f.issue, "BEFORE_APPROVAL")
	if i := syncInbox("B"); i.Count != 0 {
		t.Fatal(i)
	}
	decide("stale_baseline", "enable", 200)
	prepare(f.issue)
	change(f.issue, "SENSITIVE_NEW")
	change(control, "CONTROL_OLD")
	prepare(control)
	change(control, "CONTROL_NEW")
	var pending domain.PMMemberReminder
	if err := f.s.DB.Where("issue_id=? AND recipient=? AND state='queued'", f.issue, f.actors["B"].id).Take(&pending).Error; err != nil {
		t.Fatal(err)
	}
	detail := func(id string) string { return "/projects/" + f.project + "/reminders/" + id }
	f.get("B", detail(pending.ID), 404)
	f.mutation("A", "/grants/"+g.ResultID+"/revoke", map[string]any{}, 200, "")
	inbox := syncInbox("B")
	if inbox.Count != 1 || inbox.Items[0].Task != "公开对照" {
		t.Fatal(inbox)
	}
	var blocked domain.PMMemberReminder
	if err := f.s.DB.Take(&blocked, "id=?", pending.ID).Error; err != nil || blocked.State != "withdrawn" || blocked.DeliveredAt != nil {
		t.Fatal(blocked, err)
	}
	if raw := f.get("B", detail(pending.ID), 404); bytes.Contains(raw, []byte("SENSITIVE")) {
		t.Fatal("blocked reminder disclosed")
	}
	id := inbox.Items[0].ID
	if raw := f.get("B", detail(id), 200); !bytes.Contains(raw, []byte("CONTROL_OLD")) || !bytes.Contains(raw, []byte("CONTROL_NEW")) {
		t.Fatal("evidence missing")
	}
	f.get("C", detail(id), 404)
	f.grant("A", "B", dep, "task.read")
	if i := syncInbox("B"); i.Count != 1 || i.Items[0].ID != id {
		t.Fatal("delivery replayed or resurrected", i)
	}
	prepare(control)
	f.get("B", detail(id), 404)
	if i := syncInbox("B"); i.Count != 0 {
		t.Fatal("resolved baseline still reminds", i)
	}
	change(control, "CONTROL_NEXT")
	if i := syncInbox("B"); i.Count != 1 {
		t.Fatal(i)
	}
	decide("stale_baseline", "disable", 200)
	decide("stale_baseline", "enable", 200)
	if i := syncInbox("B"); i.Count != 0 {
		t.Fatal("withdrawn policy replayed", i)
	}
}

func TestLFP05ReminderExpiryAtDelivery(t *testing.T) {
	f := newPMFixture(t)
	dep := f.mutation("A", "/projects/"+f.project+"/issues", map[string]any{"title": "依赖"}, 200, "").ResultID
	f.grant("A", "B", f.issue, "task.read")
	f.grant("A", "B", dep, "task.read")
	f.mutation("A", "/projects/"+f.project+"/reminder-policy", map[string]any{"kind": "stale_baseline", "decision": "enable", "text": "隔离评审"}, 200, "")
	f.mutation("A", "/issues/"+f.issue+"/brief", map[string]any{"source_refs": []string{dep}}, 200, "")
	confirm04(f, rule04(f, f.issue, "OLD"))
	f.mutation("B", "/issues/"+f.issue+"/contexts", map[string]any{}, 200, "")
	confirm04(f, rule04(f, f.issue, "NEW"))
	// Shorten the existing grant through the normal grant API; no revoke event
	// runs between the natural deadline and the delivery attempt.
	deadline := time.Now().Add(800 * time.Millisecond)
	f.mutation("A", "/grants", map[string]any{"project_id": f.project, "subject_id": f.actors["B"].id, "resource": dep, "capability": "task.read", "expires_at": deadline.UTC().Format(time.RFC3339Nano)}, 200, uuid.NewString())
	time.Sleep(time.Until(deadline) + 20*time.Millisecond)
	status, raw := f.request("B", "POST", "/api/pm/v1/projects/"+f.project+"/reminders/sync", map[string]any{}, nil)
	if status != 200 || !bytes.Contains(raw, []byte(`"count":0`)) {
		t.Fatal(status, string(raw))
	}
	var row domain.PMMemberReminder
	if err := f.s.DB.Take(&row, "project_id=?", f.project).Error; err != nil || row.State != "withdrawn" || row.DeliveredAt != nil {
		t.Fatal(row, err)
	}
}
