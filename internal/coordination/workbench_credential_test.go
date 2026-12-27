package coordination

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestWorkbenchCoordinationResolvesReviewerAtDispatch(t *testing.T) {
	t.Setenv("MELDLOOP_CREDENTIAL_SECRET_FILE", "")
	t.Setenv("AGENTFLOW_SESSION_SECRET", strings.Repeat("s", 32))
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(store.PutUser(domain.User{LoginName: "owner"}))
	must(store.PutUser(domain.User{LoginName: "peer"}))
	owner, _ := store.UserByLoginName("owner")
	peer, _ := store.UserByLoginName("peer")
	must(store.SaveCoordinationConnection(owner.ID, domain.LegacyCoordinationRoute(), "original", false))
	must(store.SaveCoordinationConnection(peer.ID, domain.LegacyCoordinationRoute(), "peer-only", false))
	project := domain.Project{ID: "worker-check", Name: "fixture", OwnerID: owner.ID}
	must(store.PutProject(project))
	for _, id := range []string{"left", "right"} {
		must(store.PutIssue(domain.Issue{ID: id, ProjectID: project.ID, Title: id, Description: "initial"}))
	}
	r := store.WorkbenchCoordination
	arm := func() {
		t.Helper()
		_, err := r.Arm(project.ID, owner.ID, "left", "right", domain.LegacyCoordinationRoute())
		must(err)
	}
	change := func(text string) {
		t.Helper()
		_, err := store.PatchIssue("left", func(i *domain.Issue) error { i.Description = text; return nil })
		must(err)
	}
	calls := 0
	w := NewWorkbenchWorker(store)
	w.transport = wireContractTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.String() != "https://api.deepseek.com/chat/completions" || req.Header.Get("Authorization") != "Bearer rotated" {
			t.Fatal("wrong destination or reviewer credential")
		}
		return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader("{}")), Header: http.Header{}}, nil
	})
	arm()
	must(w.poll(context.Background()))
	change("one")
	must(store.SaveCoordinationConnection(owner.ID, domain.LegacyCoordinationRoute(), "rotated", false))
	must(w.poll(context.Background()))
	must(w.poll(context.Background()))
	desk, err := r.Desk(project.ID, owner.ID)
	must(err)
	if calls != 1 || len(desk.Checks) != 1 || desk.Checks[0].State != "failed" || desk.Checks[0].Result != nil || !strings.Contains(string(desk.Checks[0].Receipt), "http_403") {
		t.Fatal("provider denial not persisted exactly once with NULL result")
	}
	_, err = r.RetryCredential(project.ID, desk.Checks[0].ID, owner.ID, domain.LegacyCoordinationRoute())
	must(err)
	must(store.SaveCoordinationConnection(owner.ID, domain.CoordinationRoute{}, "", true))
	must(w.poll(context.Background()))
	desk, err = r.Desk(project.ID, owner.ID)
	must(err)
	if calls != 1 || len(desk.Issues) != 2 || len(desk.Checks) != 2 || desk.Checks[0].State != "failed" || !strings.Contains(string(desk.Checks[0].Receipt), "credential_unavailable") {
		t.Fatal("removal must prevent a network request and assignment")
	}
	must(store.SaveCoordinationConnection(owner.ID, domain.LegacyCoordinationRoute(), "rotated", false))
	arm()
	change("route changed")
	otherRoute := domain.CoordinationRoute{Provider: "openrouter", Model: "fixture/model"}
	must(store.SaveCoordinationConnection(owner.ID, otherRoute, "new-provider-key", false))
	must(w.poll(context.Background()))
	desk, err = r.Desk(project.ID, owner.ID)
	must(err)
	if calls != 1 || len(desk.Checks) == 0 || !strings.Contains(string(desk.Checks[0].Receipt), "route_changed") {
		t.Fatal("pending watch did not stop on route change")
	}
	must(store.SaveCoordinationConnection(owner.ID, domain.LegacyCoordinationRoute(), "rotated", false))
	arm()
	change("two")
	project.OwnerID = peer.ID
	must(store.PutProject(project))
	must(w.poll(context.Background()))
	desk, err = r.Desk(project.ID, peer.ID)
	must(err)
	if calls != 1 || desk.Checks[0].State != "cancelled" {
		t.Fatal("revoked reviewer was dispatched")
	}
}
