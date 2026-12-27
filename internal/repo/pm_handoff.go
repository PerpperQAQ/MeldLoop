package repo

import (
	"agentflow/internal/domain"
	"gorm.io/gorm/clause"
)

// HandoffBrief builds a fresh view for the signed-in recipient under the project permission fence.
func (r *PMRepo) HandoffBrief(actor, issue string) (any, error) {
	return r.ReadSnapshot(func(s *PMRepo) (any, error) {
		task, err := s.IssueScope(issue)
		if err != nil {
			return nil, err
		}
		var project domain.PMProject
		if err := s.DB.Clauses(clause.Locking{Strength: "SHARE"}).Take(&project, "project_id=?", task.ProjectID).Error; err != nil {
			return nil, pmNotFound
		}
		context, err := s.contextPlan(actor, issue)
		if err != nil {
			return nil, err
		}
		plans, err := s.impactPlans(actor, task.ProjectID, issue)
		if err != nil {
			return nil, err
		}
		type check struct {
			Name  string `json:"name"`
			State string `json:"state"`
		}
		type entry struct {
			Decision    string              `json:"decision"`
			Revision    uint64              `json:"revision"`
			Instruction string              `json:"instruction"`
			State       string              `json:"state"`
			Item        domain.PMImpactItem `json:"item"`
			Bundle      string              `json:"bundle,omitempty"`
			BundleState string              `json:"bundle_state,omitempty"`
			Checks      []check             `json:"checks"`
		}
		entries := []entry{}
		for _, plan := range plans {
			for _, item := range plan.Items {
				if item.IssueID != issue {
					continue
				}
				x := entry{Decision: plan.Decision.ID, Revision: plan.Decision.Revision, Instruction: plan.Decision.Instruction, State: plan.State, Item: item, Checks: []check{}}
				var latest domain.PMFixedReview
				if err := s.DB.Where("decision_id=?", plan.Decision.ID).Order("revision DESC").Limit(1).Find(&latest).Error; err != nil {
					return nil, err
				}
				if latest.ID != "" {
					d, c, err := s.reviewScope(plan.Decision.ID)
					if err != nil {
						return nil, err
					}
					view, err := s.fixedView(latest, d, c, false)
					if err != nil {
						return nil, err
					}
					x.Bundle, x.BundleState = latest.ID, view.Status
					if view.Status == "failed" || view.Status == "unknown" || view.Status == "incomplete" {
						m, err := s.reviews.Load(latest.ID)
						if err != nil {
							return nil, err
						}
						for _, test := range m.Checks {
							if test.State == "failed" || test.State == "unknown" {
								x.Checks = append(x.Checks, check{test.Name, test.State})
							}
						}
					}
				}
				entries = append(entries, x)
			}
		}
		return map[string]any{"input": context.Input, "decisions": entries, "revision": project.Revision}, nil
	})
}
