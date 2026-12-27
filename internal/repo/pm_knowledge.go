package repo

import (
	"encoding/json"

	"agentflow/internal/domain"
	"gorm.io/gorm/clause"
)

type knowledgeNote struct {
	Reason string `json:"reason"`
	Limits string `json:"limits"`
}

type knowledgeRule struct {
	domain.PMRuleVersion
	ReplacedBy string `json:"replaced_by,omitempty"`
}

type confirmedKnowledge struct {
	knowledgeNote
	ID          string   `json:"id"`
	Decision    string   `json:"decision"`
	Instruction string   `json:"instruction"`
	Bundle      string   `json:"bundle"`
	State       string   `json:"state"`
	Tasks       []string `json:"tasks"`
	Rules       []string `json:"rules"`
	Revision    uint64   `json:"revision"`
	Successor   string   `json:"newer_bundle,omitempty"`
}

// Published notes retain the authorization and validity of their original decision and fixed evidence.
func (r *PMRepo) MemberKnowledge(actor, project string) (any, error) {
	return r.ReadSnapshot(func(s *PMRepo) (any, error) {
		var p domain.PMProject
		if err := s.DB.Clauses(clause.Locking{Strength: "SHARE"}).Take(&p, "project_id=?", project).Error; err != nil {
			return nil, pmNotFound
		}
		if !hasPM(s.DB, actor, project, project, "project.read") {
			return nil, pmNotFound
		}
		issues, err := s.Issues(actor, project)
		if err != nil {
			return nil, err
		}
		scopes := []string{project}
		tasks := []overviewTask{}
		for _, issue := range issues {
			scopes = append(scopes, issue.ID)
			tasks = append(tasks, overviewTask{issue.ID, issue.Title, issue.Status})
		}
		rules := []domain.PMRuleVersion{}
		if err := s.DB.Where("project_id=? AND scope_id IN ? AND state IN ?", project, scopes, []string{"effective", "superseded"}).Order("name,scope_id,version DESC").Find(&rules).Error; err != nil {
			return nil, err
		}
		next := map[string]string{}
		for _, v := range rules {
			if v.PreviousID != "" {
				next[v.PreviousID] = v.ID
			}
		}
		items := make([]knowledgeRule, 0, len(rules))
		for _, v := range rules {
			items = append(items, knowledgeRule{v, next[v.ID]})
		}
		var notes []domain.PMReviewAction
		if err := s.DB.Table("pm_review_actions a").Select("a.*").Joins("JOIN pm_fixed_reviews b ON b.id=a.bundle_id").Where("b.project_id=? AND a.kind='knowledge' AND a.state='confirmed'", project).Order("a.revision DESC").Find(&notes).Error; err != nil {
			return nil, err
		}
		entries := []confirmedKnowledge{}
		for _, note := range notes {
			var b domain.PMFixedReview
			if err := s.DB.Take(&b, "id=?", note.BundleID).Error; err != nil {
				return nil, err
			}
			d, c, err := s.reviewScope(b.DecisionID)
			if err != nil {
				return nil, err
			}
			if !impactReadable(s.DB, actor, c) {
				continue
			}
			status, err := s.fixedView(b, d, c, false)
			if err != nil {
				return nil, err
			}
			state := status.Status
			var newer string
			if state == "passed" {
				state = "effective"
				for _, action := range status.Actions {
					if action.Kind == "review" {
						if action.State == "accepted" {
							state = "effective"
						} else {
							state = "withdrawn"
						}
					}
				}
			} else if state == "superseded" {
				if err := s.DB.Model(&domain.PMFixedReview{}).Select("id").Where("decision_id=?", d.ID).Order("revision DESC").Limit(1).Scan(&newer).Error; err != nil {
					return nil, err
				}
			}
			entry := confirmedKnowledge{ID: note.ID, Decision: d.ID, Instruction: d.Instruction, Bundle: b.ID, State: state, Revision: note.Revision, Tasks: []string{c.LeftIssue, c.RightIssue}, Rules: []string{c.LeftRef, c.RightRef}, Successor: newer}
			if err := json.Unmarshal([]byte(note.Receipt), &entry.knowledgeNote); err != nil {
				return nil, err
			}
			entries = append(entries, entry)
		}
		return map[string]any{"rules": items, "entries": entries, "tasks": tasks}, nil
	})
}
