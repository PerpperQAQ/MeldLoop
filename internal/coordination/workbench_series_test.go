package coordination

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestScopedWatchCallsAtMostTheChosenBudget(t *testing.T) {
	t.Setenv("MELDLOOP_CREDENTIAL_SECRET_FILE", "")
	t.Setenv("AGENTFLOW_SESSION_SECRET", strings.Repeat("z", 32))
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.PutUser(domain.User{LoginName: "reviewer"}))
	reviewer, _ := s.UserByLoginName("reviewer")
	p := domain.Project{ID: "s11-series", Name: "预约", OwnerID: reviewer.ID}
	must(s.PutProject(p))
	route := domain.LegacyCoordinationRoute()
	must(s.SaveCoordinationConnection(reviewer.ID, route, "isolated", false))
	for _, id := range []string{"api", "page"} {
		must(s.PutIssue(domain.Issue{ID: id, ProjectID: p.ID, Title: id, Description: "v1"}))
	}
	_, err = s.WorkbenchCoordination.ArmSeries(p.ID, reviewer.ID, "api", "page", route, 2, "interface_incompatible")
	must(err)
	w := NewWorkbenchWorker(s)
	calls := 0
	w.transport = wireContractTransport(func(req *http.Request) (*http.Response, error) {
		var body struct{ Messages []struct{ Content string } }
		must(json.NewDecoder(req.Body).Decode(&body))
		if len(body.Messages) != 2 || !strings.Contains(body.Messages[0].Content, "只核对两项任务间接口") {
			t.Fatal("missing review scope")
		}
		var sources []evidence
		must(json.Unmarshal([]byte(body.Messages[1].Content), &sources))
		if len(sources) != 2 {
			t.Fatal("wrong source count")
		}
		result, _ := json.Marshal(map[string]any{"result": "no_conflict_in_coverage", "refs": []string{sources[0].Ref, sources[1].Ref}, "explanation": "两个版本一致"})
		calls++
		response, _ := json.Marshal(map[string]any{"id": fmt.Sprintf("isolated-%d", calls), "model": "fixture", "usage": map[string]int{"total_tokens": 9}, "choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]string{"content": string(result)}}}})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(response))), Header: http.Header{}}, nil
	})
	for _, item := range []struct {
		version string
		calls   int
	}{{"v1", 0}, {"v2", 1}, {"v2", 1}, {"v3", 2}, {"v4", 2}} {
		_, err = s.PatchIssue("page", func(i *domain.Issue) error { i.Description = item.version; return nil })
		must(err)
		must(w.poll(context.Background()))
		if calls != item.calls {
			t.Fatalf("%s: got %d calls, want %d", item.version, calls, item.calls)
		}
	}
	desk, err := s.WorkbenchCoordination.Desk(p.ID, reviewer.ID)
	must(err)
	if len(desk.Checks) != 2 || desk.Checks[0].State != "no_conflict_in_coverage" || desk.Checks[1].State != "no_conflict_in_coverage" {
		t.Fatal("missing completed receipts", desk.Checks)
	}
}
