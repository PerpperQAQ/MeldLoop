package repo

import (
	"agentflow/internal/domain"
	"errors"
	"testing"
)

func TestWorkbenchWatchBudget(t *testing.T) {
	s := testStoreWithGenericTemplates(t)
	r := s.WorkbenchCoordination
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.PutUser(domain.User{LoginName: "budget-owner"}))
	owner, _ := s.UserByLoginName("budget-owner")
	must(s.PutUser(domain.User{LoginName: "budget-maintainer"}))
	worker, _ := s.UserByLoginName("budget-maintainer")
	p := domain.Project{ID: "bounded", Key: "BUDGET", Name: "预算检查", OwnerID: owner.ID, Members: []domain.ProjectMember{{UserID: worker.ID, Role: "maintainer"}}}
	must(s.PutProject(p))
	for n, id := range []string{"one", "two"} {
		must(s.PutIssue(domain.Issue{ID: id, Number: n + 1, ProjectID: p.ID, Title: id, Description: "v1"}))
	}
	change := func(text string) {
		_, e := s.PatchIssue("one", func(i *domain.Issue) error { i.Description = text; return nil })
		must(e)
	}
	arm := func(n int) CoordinationWatch {
		v, e := r.ArmSeries(p.ID, worker.ID, "one", "two", domain.LegacyCoordinationRoute(), n, "interface_incompatible")
		must(e)
		return v
	}
	claim := func(want bool) *CoordinationWatch {
		w, e := r.Claim(p.ID)
		must(e)
		if (w != nil) != want {
			t.Fatal("unexpected claim", w)
		}
		return w
	}
	series := arm(2)
	change("v2")
	w := claim(true)
	must(r.Finish(w, "no_conflict_in_coverage", nil, nil))
	claim(false)
	if err := r.Finish(w, "no_conflict_in_coverage", nil, nil); !errors.Is(err, ErrCoordStale) {
		t.Fatal(err)
	}
	change("v3")
	w = claim(true)
	if w.Remaining != 1 || w.SeriesID != series.ID || w.ReviewFocus != "interface_incompatible" {
		t.Fatal(w)
	}
	must(r.Finish(w, "candidate", nil, nil))
	change("v4")
	claim(false)
	series = arm(4)
	change("v5")
	w = claim(true)
	must(r.Cancel(p.ID, series.ID, worker.ID))
	must(r.Finish(w, "candidate", nil, nil))
	change("v6")
	claim(false)
	arm(2)
	change("v7")
	w = claim(true)
	must(r.Finish(w, "failed", nil, nil))
	change("v8")
	claim(false)
	arm(2)
	p.Members = []domain.ProjectMember{}
	must(s.PutProject(p))
	p.Members = []domain.ProjectMember{{UserID: worker.ID, Role: "maintainer"}}
	must(s.PutProject(p))
	change("v9")
	claim(false)
}
