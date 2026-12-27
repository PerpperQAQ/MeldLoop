package repo

import (
	"agentflow/internal/domain"
	"encoding/json"
	"errors"
	"testing"
)

func TestWorkbenchCoordinationReview(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r := s.WorkbenchCoordination
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	var ids []int64
	for _, name := range []string{"coord-owner", "coord-writer", "coord-viewer", "coord-stranger"} {
		must(s.PutUser(domain.User{LoginName: name}))
		u, _ := s.UserByLoginName(name)
		ids = append(ids, u.ID)
	}
	owner, writer, viewer, outsider := ids[0], ids[1], ids[2], ids[3]
	p := domain.Project{ID: "coord", Name: "Coord", OwnerID: owner, Members: []domain.ProjectMember{{UserID: writer, Role: "member"}, {UserID: viewer, Role: "viewer"}}}
	must(s.PutProject(p))
	for _, id := range []string{"left", "right"} {
		must(s.PutIssue(domain.Issue{ID: id, ProjectID: p.ID, Title: id, Description: "v1"}))
	}
	d, e := r.Desk(p.ID, viewer)
	must(e)
	if len(d.Members) != 2 || len(d.Issues) != 2 || d.HasRepository {
		t.Fatal(d)
	}
	must(s.PutProject(domain.Project{ID: "other-coord", Name: "Other", OwnerID: owner}))
	must(s.PutRepository(domain.Repository{ID: "other-repo", ProjectID: "other-coord", Name: "Other"}))
	d, e = r.Desk(p.ID, owner)
	must(e)
	if d.HasRepository {
		t.Fatal("another project's repository counts toward review")
	}
	must(s.PutRepository(domain.Repository{ID: "coord-repo", ProjectID: p.ID, Name: "Coord"}))
	doneIssue, e := s.PatchIssue("left", func(i *domain.Issue) error { i.Status = "done"; return nil })
	must(e)
	d, e = r.Desk(p.ID, owner)
	must(e)
	if !d.HasRepository {
		t.Fatal("registered repository missing")
	}
	for _, issue := range d.Issues {
		if issue.Completed != (issue.ID == doneIssue.ID) {
			t.Fatal("incorrect task completion", issue)
		}
	}
	if _, e = r.Desk(p.ID, outsider); !errors.Is(e, ErrCoordAccess) {
		t.Fatal(e)
	}
	if _, e = r.Arm(p.ID, writer, "left", "right", domain.LegacyCoordinationRoute()); !errors.Is(e, ErrCoordAccess) {
		t.Fatal(e)
	}
	w, e := r.Arm(p.ID, owner, "left", "right", domain.LegacyCoordinationRoute())
	must(e)
	claim, e := r.Claim(p.ID)
	must(e)
	if claim != nil {
		t.Fatal("unchanged sources were submitted")
	}
	_, e = s.PatchIssue("left", func(i *domain.Issue) error { i.Description = "v2"; return nil })
	must(e)
	claim, e = r.Claim(p.ID)
	must(e)
	if claim == nil || claim.ID != w.ID {
		t.Fatal("missing change")
	}
	again, e := r.Claim(p.ID)
	must(e)
	if again != nil {
		t.Fatal("duplicate submission")
	}
	must(r.Finish(claim, "failed", json.RawMessage(`{"error":"credential_unavailable"}`), nil))
	next, e := r.RetryCredential(p.ID, w.ID, owner, domain.LegacyCoordinationRoute())
	must(e)
	if _, e = r.RetryCredential(p.ID, w.ID, owner, domain.LegacyCoordinationRoute()); !errors.Is(e, ErrCoordStale) {
		t.Fatal(e)
	}
	claim, e = r.Claim(p.ID)
	must(e)
	if claim == nil || claim.ID != next.ID {
		t.Fatal("did not resume saved change")
	}
	must(r.Finish(claim, "candidate", nil, nil))
	decision := CoordinationDecision{Instruction: "align", Tasks: []CoordinationTask{{Title: "repair", Acceptance: "verify A", Owner: owner}, {Title: "verify", Acceptance: "verify B", Owner: viewer}}}
	if e = r.Confirm(p.ID, claim.ID, owner, decision); !errors.Is(e, ErrCoordInput) {
		t.Fatal(e)
	}
	d, e = r.Desk(p.ID, owner)
	must(e)
	if len(d.Issues) != 2 {
		t.Fatal("partial assignment")
	}
	decision.Tasks[1].Owner = writer
	if e = r.Confirm(p.ID, claim.ID, writer, decision); !errors.Is(e, ErrCoordAccess) {
		t.Fatal(e)
	}
	p.Members = []domain.ProjectMember{}
	must(s.PutProject(p))
	if e = r.Confirm(p.ID, claim.ID, owner, decision); !errors.Is(e, ErrCoordInput) {
		t.Fatal("revoked owner", e)
	}
	d, e = r.Desk(p.ID, owner)
	must(e)
	if len(d.Issues) != 2 || d.Checks[0].State != "candidate" || len(d.Checks[0].Decision) != 0 {
		t.Fatal("revoked assignee unexpectedly produced a partial decision", d.Checks[0])
	}
	apiChange := func(text string) {
		_, err := s.PatchIssue("right", func(i *domain.Issue) error { i.Description = text; return nil })
		must(err)
	}
	apiChange("v2")
	decision.Tasks[1].Owner = owner
	if e = r.Confirm(p.ID, claim.ID, owner, decision); !errors.Is(e, ErrCoordStale) {
		t.Fatal(e)
	}
	_, e = r.Arm(p.ID, owner, "left", "right", domain.LegacyCoordinationRoute())
	must(e)
	apiChange("v3")
	claim, e = r.Claim(p.ID)
	must(e)
	must(r.Finish(claim, "candidate", nil, nil))
	must(r.Confirm(p.ID, claim.ID, owner, decision))
	if e = r.Confirm(p.ID, claim.ID, owner, decision); !errors.Is(e, ErrCoordStale) {
		t.Fatal(e)
	}
	d, e = r.Desk(p.ID, owner)
	must(e)
	if len(d.Issues) != 4 || len(s.Tasks()) != 0 {
		t.Fatal("expected exactly two new issues, no executions")
	}
	// Changed requirements must block an old build receipt before it can be used.
	apiChange("v4")
	if err := r.CloseWithBundle(p.ID, claim.ID, owner, "", ""); !errors.Is(err, ErrCoordStale) {
		t.Fatalf("expected source drift to block closure, got %v", err)
	}
	if err := r.CloseWithBundle(p.ID, claim.ID, outsider, "", ""); !errors.Is(err, ErrCoordAccess) {
		t.Fatalf("expected current permission check, got %v", err)
	}
	d, e = r.Desk(p.ID, owner)
	must(e)
	if len(d.Checks) == 0 || d.Checks[0].State != "assigned" {
		t.Fatal("failed closure changed state")
	}

}
