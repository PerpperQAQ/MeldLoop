package repo

import (
	"agentflow/internal/domain"
	"gorm.io/gorm/clause"
)

type overviewTask struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

type overviewAction struct {
	ID          string       `json:"id"`
	Task        overviewTask `json:"task"`
	Instruction string       `json:"instruction"`
	State       string       `json:"state"`
}

// MemberOverview reads assignments, source versions and access under the same project fence.
func (r *PMRepo) MemberOverview(actor, project, item string) (any, error) {
	return r.ReadSnapshot(func(s *PMRepo) (any, error) {
		var p domain.PMProject
		if err := s.DB.Clauses(clause.Locking{Strength: "SHARE"}).Take(&p, "project_id=?", project).Error; err != nil {
			return nil, pmNotFound
		}
		issues, err := s.Issues(actor, project)
		if err != nil {
			return nil, err
		}
		tasks := make([]overviewTask, 0, len(issues))
		byID := make(map[string]overviewTask, len(issues))
		for _, issue := range issues {
			t := overviewTask{issue.ID, issue.Title, issue.Status}
			tasks = append(tasks, t)
			byID[t.ID] = t
		}
		var assignments []domain.PMImpactItem
		q := s.DB.Model(&domain.PMImpactItem{}).Select("pm_impact_items.*").
			Joins("JOIN pm_impact_decisions d ON d.id=pm_impact_items.decision_id").
			Where("d.project_id=? AND pm_impact_items.owner=? AND pm_impact_items.state IN ?", project, actor, []string{"pending", "acknowledged", "changed"})
		if item != "" {
			q = q.Where("pm_impact_items.id=?", item)
		}
		if err = q.Order("d.created_at DESC, pm_impact_items.id").Find(&assignments).Error; err != nil {
			return nil, err
		}
		actions := []overviewAction{}
		for _, a := range assignments {
			d, c, e := s.reviewScope(a.DecisionID)
			if e != nil {
				return nil, e
			}
			if !impactReadable(s.DB, actor, c) || !hasPM(s.DB, actor, project, a.IssueID, "task.execute") {
				continue
			}
			current, e := impactCurrent(s.DB, c)
			if e != nil {
				return nil, e
			}
			if !current {
				continue
			}
			action := overviewAction{a.ID, byID[a.IssueID], d.Instruction, a.State}
			if item != "" {
				sources := make([]map[string]any, 0, 2)
				for _, side := range [][2]string{{c.LeftIssue, c.LeftRef}, {c.RightIssue, c.RightRef}} {
					var v domain.PMRuleVersion
					if e = s.DB.Take(&v, "id=? AND project_id=? AND scope_id IN ? AND state='effective'", side[1], project, []string{side[0], project}).Error; e != nil {
						return nil, pmNotFound
					}
					sources = append(sources, map[string]any{"task": byID[side[0]].Title, "name": v.Name, "version": v.Version, "body": v.Body, "ref": v.ID})
				}
				detail := map[string]any{"action": action, "sources": sources}
				if s.checkVisible(actor, c) {
					detail["check"] = map[string]any{"id": c.ID, "revision": c.Revision}
				}
				return detail, nil
			}
			actions = append(actions, action)
		}
		if item != "" {
			return nil, pmNotFound
		}
		// A task appears once regardless of how many current assignments establish the relationship.
		wanted := map[string]bool{}
		for _, a := range actions {
			wanted[a.Task.ID] = true
		}
		var participating []string
		if err := s.DB.Model(&PMParticipation{}).Where("project_id=? AND member=?", project, actor).Pluck("issue_id", &participating).Error; err != nil {
			return nil, err
		}
		for _, id := range participating {
			wanted[id] = true
		}
		handoffs := []overviewTask{}
		for _, t := range tasks {
			if wanted[t.ID] {
				handoffs = append(handoffs, t)
			}
		}
		return map[string]any{"handoffs": handoffs, "actions": actions, "tasks": tasks, "revision": p.Revision,
			"can_review": hasPM(s.DB, actor, project, project, "coordination.review"),
			"can_decide": hasPM(s.DB, actor, project, project, "rule.decide")}, nil
	})
}
