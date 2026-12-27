package repo

import (
	"agentflow/internal/authorization"
	"agentflow/internal/domain"
	"encoding/json"
	"errors"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"slices"
	"strings"
	"time"
)

const baselineCategory = "stale_baseline"

func reminderPolicy(tx *gorm.DB, project string) (domain.PMReminderPolicy, error) {
	row := domain.PMReminderPolicy{ProjectID: project}
	err := tx.Take(&row, "project_id=?", project).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = nil
	}
	return row, err
}
func (r *PMRepo) ReminderPolicy(actor, project string) (any, error) {
	return r.ReadSnapshot(func(s *PMRepo) (any, error) {
		if !hasPM(s.DB, actor, project, project, "coordination.review") {
			return nil, pmNotFound
		}
		return reminderPolicy(s.DB, project)
	})
}
func setReminderPolicy(tx *gorm.DB, actor, project string, req PMMutation) error {
	if req.Kind != baselineCategory {
		return pmError(422, "CATEGORY_OBSERVATION_ONLY")
	}
	reason := strings.TrimSpace(req.Text)
	if reason == "" || len(reason) > 255 || (req.Decision != "enable" && req.Decision != "disable") {
		return pmError(422, "INVALID_REVIEW_DECISION")
	}
	row := domain.PMReminderPolicy{ProjectID: project, Enabled: req.Decision == "enable", Reviewer: actor, Evidence: reason, UpdatedAt: time.Now().UTC()}
	if err := tx.Save(&row).Error; err != nil {
		return err
	}
	if !row.Enabled {
		return tx.Model(&domain.PMMemberReminder{}).Where("project_id=? AND state IN ?", project, []string{"queued", "delivered"}).Update("state", "withdrawn").Error
	}
	return nil
}

// Route only to the person who selected a baseline for this task. The latest
// selection wins even if an earlier selection contains more source material.
func queueBaselineReminders(tx *gorm.DB, event domain.PMOutbox, rule domain.PMRuleVersion) error {
	policy, err := reminderPolicy(tx, event.ProjectID)
	if err != nil || !policy.Enabled || rule.PreviousID == "" {
		return err
	}
	var selections []struct{ Recipient, IssueID, ContextID, Payload string }
	q := `SELECT o.subject_id AS recipient,c.issue_id,c.id AS context_id,c.payload
 FROM pm_operations o JOIN pm_task_contexts c ON c.id=o.result_id AND c.project_id=o.project_id
 WHERE o.project_id=? AND o.action='context.prepare' AND (c.issue_id=? OR c.project_id=?)
 AND NOT EXISTS (SELECT 1 FROM pm_operations newer WHERE newer.project_id=o.project_id AND newer.subject_id=o.subject_id AND newer.action=o.action AND newer.resource=o.resource AND newer.revision>o.revision)`
	if err := tx.Raw(q, event.ProjectID, rule.ScopeID, rule.ScopeID).Scan(&selections).Error; err != nil {
		return err
	}
	for _, sel := range selections {
		var input domain.PMContextInput
		if err := json.Unmarshal([]byte(sel.Payload), &input); err != nil {
			return err
		}
		if slices.Contains(input.Missing, "dependency_unavailable") {
			continue
		}
		for _, old := range input.Rules {
			if old.ScopeID != rule.ScopeID || old.Name != rule.Name || old.Version >= rule.Version {
				continue
			}
			row := domain.PMMemberReminder{ID: authorization.Key(event.ProjectID, sel.Recipient, sel.ContextID, rule.ID), ProjectID: event.ProjectID, Recipient: sel.Recipient, IssueID: sel.IssueID, ContextID: sel.ContextID, OldRef: old.ID, NewRef: rule.ID, State: "queued", EventID: event.ID, CreatedAt: event.CreatedAt}
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

type PMReminderView struct {
	ID          string               `json:"id"`
	IssueID     string               `json:"issue_id"`
	Task        string               `json:"task"`
	ContextID   string               `json:"context_id"`
	ContextHash string               `json:"context_hash"`
	Name        string               `json:"name"`
	Previous    domain.PMRuleVersion `json:"previous"`
	Current     domain.PMRuleVersion `json:"current"`
}

// The caller holds the project lock through the visibility check and state
// transition. The references stored in the outbox confer no authority.
func (s *PMRepo) visibleReminder(row domain.PMMemberReminder) (*PMReminderView, error) {
	var selection domain.PMOperation
	err := s.DB.Where("project_id=? AND subject_id=? AND action='context.prepare' AND resource=?", row.ProjectID, row.Recipient, row.IssueID).Order("revision DESC").Take(&selection).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if selection.ResultID != row.ContextID {
		return nil, nil
	}
	plan, err := s.StoredTaskContext(row.Recipient, row.IssueID, row.ContextID)
	if errors.Is(err, pmNotFound) || errors.Is(err, pmForbidden) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var current domain.PMRuleVersion
	err = s.DB.Take(&current, "id=? AND project_id=? AND state='effective'", row.NewRef, row.ProjectID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if current.ScopeID == row.ProjectID {
		if !hasPM(s.DB, row.Recipient, row.ProjectID, row.ProjectID, "project.read") {
			return nil, nil
		}
	} else if !hasPM(s.DB, row.Recipient, row.ProjectID, current.ScopeID, "task.read") {
		return nil, nil
	}
	for _, old := range plan.Input.Rules {
		if old.ID == row.OldRef && old.ScopeID == current.ScopeID && old.Name == current.Name && old.Version < current.Version {
			return &PMReminderView{row.ID, row.IssueID, plan.Input.Goal, plan.ID, plan.InputHash, current.Name, old, current}, nil
		}
	}
	return nil, nil
}
func (s *PMRepo) withdrawHidden(project, subject string) error {
	var rows []domain.PMMemberReminder
	if err := s.DB.Where("project_id=? AND recipient=? AND state IN ?", project, subject, []string{"queued", "delivered"}).Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		view, err := s.visibleReminder(row)
		if err != nil {
			return err
		}
		if view == nil {
			if err := s.DB.Model(&row).Update("state", "withdrawn").Error; err != nil {
				return err
			}
		}
	}
	return nil
}

type PMReminderSummary struct {
	ID   string `json:"id"`
	Task string `json:"task"`
	Name string `json:"name"`
	Old  uint64 `json:"old_version"`
	New  uint64 `json:"new_version"`
}
type PMMemberInbox struct {
	Items []PMReminderSummary `json:"items"`
	Count int                 `json:"count"`
}

func (r *PMRepo) MemberReminders(actor, project, id string) (any, error) {
	var result any
	if id == "" {
		var present bool
		if err := r.DB.Raw("SELECT EXISTS(SELECT 1 FROM pm_member_reminders WHERE project_id=? AND recipient=? AND state IN ('queued','delivered'))", project, actor).Scan(&present).Error; err != nil {
			return nil, err
		}
		if !present {
			return PMMemberInbox{Items: []PMReminderSummary{}}, nil
		}
	}
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		var p domain.PMProject
		// Sync takes the same lock used by revoke, context preparation and confirmation.
		strength := "UPDATE"
		if id != "" {
			strength = "SHARE"
		}
		err := tx.Clauses(clause.Locking{Strength: strength}).Take(&p, "project_id=?", project).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return pmNotFound
		}
		if err != nil {
			return err
		}
		policy, err := reminderPolicy(tx, project)
		if err != nil {
			return err
		}
		inbox := PMMemberInbox{Items: []PMReminderSummary{}}
		s := r.withDB(tx)
		if id != "" {
			var row domain.PMMemberReminder
			if !policy.Enabled {
				return pmNotFound
			}
			err = tx.Take(&row, "project_id=? AND recipient=? AND id=? AND state='delivered'", project, actor, id).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return pmNotFound
			}
			if err != nil {
				return err
			}
			v, err := s.visibleReminder(row)
			if err != nil {
				return err
			}
			if v == nil {
				return pmNotFound
			}
			result = v
			return nil
		}
		if policy.Enabled {
			var rows []domain.PMMemberReminder
			if err := tx.Where("project_id=? AND recipient=? AND state IN ?", project, actor, []string{"queued", "delivered"}).Order("created_at DESC,id").Find(&rows).Error; err != nil {
				return err
			}
			for _, row := range rows {
				view, err := s.visibleReminder(row)
				if err != nil {
					return err
				}
				if view == nil {
					if err := tx.Model(&row).Update("state", "withdrawn").Error; err != nil {
						return err
					}
					continue
				}
				if row.State == "queued" {
					if err := tx.Model(&row).Updates(map[string]any{"state": "delivered", "delivered_at": time.Now().UTC()}).Error; err != nil {
						return err
					}
				}
				inbox.Items = append(inbox.Items, PMReminderSummary{view.ID, view.Task, view.Name, view.Previous.Version, view.Current.Version})
			}
		}
		inbox.Count = len(inbox.Items)
		result = inbox
		return nil
	})
	return result, err
}
