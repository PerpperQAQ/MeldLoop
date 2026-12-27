package httpapi

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestPMTaskSearchRespectsTaskGrants(t *testing.T) {
	f := newPMFixture(t)
	match := func(actor, query string, want ...string) {
		t.Helper()
		var reply struct {
			Data struct{ Items []map[string]string }
		}
		b := f.get(actor, "/task-search?q="+url.QueryEscape(query), 200)
		if err := json.Unmarshal(b, &reply); err != nil {
			t.Fatal(err)
		}
		if len(reply.Data.Items) != len(want) {
			t.Fatalf("expected %v, got %v", want, reply.Data.Items)
		}
		for i, row := range reply.Data.Items {
			if len(row) != 4 || row["id"] != want[i] || row["project_id"] != f.project || row["project_name"] == "" || row["title"] == "" {
				t.Fatal(row)
			}
		}
	}
	match("A", f.issue, f.issue)
	f.grant("A", "B", f.project, "project.read")
	match("B", "Private design")
	taskGrant := f.grant("A", "B", f.issue, "task.read")
	match("B", "Private design", f.issue)
	match("B", "%")
	f.mutation("A", "/grants/"+taskGrant.ResultID+"/revoke", map[string]any{}, 200, "")
	match("B", f.issue)
	inherited := f.grant("A", "B", f.project, "task.read")
	match("B", f.issue, f.issue)
	if err := f.s.DB.Table("pm_grants").Where("id = ?", inherited.ResultID).Update("expires_at", time.Now().UTC().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	match("B", f.issue)
	f.get("A", "/task-search?q=", 422)
	f.get("A", "/task-search?q="+strings.Repeat("A", 129), 422)
}
