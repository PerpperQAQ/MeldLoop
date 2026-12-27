package repo

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"agentflow/internal/domain"
)

// The driver provides a new, private socket-only MySQL for each invocation.
func TestDesktopRecoveryFixture(t *testing.T) {
	root := os.Getenv("LFP_DESKTOP_TEST_ROOT")
	if root == "" {
		t.Skip("requires disposable MySQL from desktop-cut/run.py")
	}
	s, err := Open("root@unix(" + filepath.Join(root, "db.sock") + ")/desktop_drill?parseTime=true&charset=utf8mb4")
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
	user := func(name string) int64 {
		if password := os.Getenv("LFP_DESKTOP_TEST_LOGIN"); password != "" && name == "booking-team-owner" {
			u, err := s.CreateLocalAccount(name, password, true)
			must(err)
			return u.ID
		}
		must(s.PutUser(domain.User{LoginName: name}))
		u, ok := s.UserByLoginName(name)
		if !ok {
			t.Fatal(name)
		}
		return u.ID
	}
	shared := user("shared-viewer")
	for _, id := range []string{"booking-team", "foreign-team"} {
		owner, writer := user(id+"-owner"), user(id+"-writer")
		rid := id + "-repo"
		thread := id + "-thread"
		must(s.PutProject(domain.Project{ID: id, Name: id, OwnerID: owner, DefaultRepositoryID: rid, Members: []domain.ProjectMember{{UserID: writer, Role: "member"}, {UserID: shared, Role: "viewer"}}}))
		must(s.PutRepository(domain.Repository{ID: rid, ProjectID: id, Name: rid, LocalPath: filepath.Join(root, "work", id)}))
		must(s.PutAssistantSession(owner, domain.AssistantSession{ID: thread, ProjectID: id, Title: "private-title-marker", Messages: []domain.AssistantMessage{{Role: "user", Content: "private-chat-marker"}}}))
		for i, name := range []string{"producer", "consumer"} {
			must(s.PutIssue(domain.Issue{ID: id + name, ProjectID: id, Title: name, Number: i + 1, Description: "time is in seconds", RepositoryID: rid, RepositoryIDs: []string{rid}, ConversationSessionID: thread}))
		}
		must(s.PutComment(domain.IssueComment{ID: id + "-comment", IssueID: id + "producer", Body: "v1\n核对单位", CreatedAt: time.Now().UTC()}))
		reviewer := s.WorkbenchCoordination
		_, e := reviewer.Arm(id, owner, id+"producer", id+"consumer", domain.LegacyCoordinationRoute())
		must(e)
		_, e = s.PatchIssue(id+"producer", func(i *domain.Issue) error { i.Description = "time is in milliseconds"; return nil })
		must(e)
		check, e := reviewer.Claim(id)
		must(e)
		if check == nil {
			t.Fatal("change not claimed")
		}
		var sources []CoordinationSource
		must(json.Unmarshal(check.Sources, &sources))
		result, e := json.Marshal(map[string]any{"result": "candidate", "refs": []string{sources[0].Ref, sources[1].Ref}, "explanation": "milliseconds versus seconds"})
		must(e)
		receipt, e := json.Marshal(map[string]any{"id": "fixture-" + check.ID, "check_id": check.ID, "event_id": check.SourceDigest, "model": check.RequestedModel, "provider": check.ModelProvider, "usage": map[string]int{"total_tokens": 37}})
		must(e)
		must(reviewer.Finish(check, "candidate", receipt, result))
		decision := CoordinationDecision{Instruction: "use milliseconds", Tasks: []CoordinationTask{{Title: "align producer", Acceptance: "returns milliseconds", Owner: owner}, {Title: "align consumer", Acceptance: "reads milliseconds", Owner: writer}}}
		must(reviewer.Confirm(id, check.ID, owner, decision))
		if !errors.Is(reviewer.Confirm(id, check.ID, owner, decision), ErrCoordStale) {
			t.Fatal("duplicate confirmation")
		}
		desk, e := reviewer.Desk(id, shared)
		must(e)
		if len(desk.Issues) != 4 || len(desk.Checks) != 1 {
			t.Fatal("unexpected desktop state")
		}
	}
}
