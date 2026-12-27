package repo

import (
	"agentflow/internal/authorization"
	"agentflow/internal/domain"
	"encoding/json"
	"errors"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// The project mutation already holds the project lock. Bind immutable source
// versions in the same commit as the event, before another writer can replace them.
func recordPMChecks(tx *gorm.DB, event domain.PMOutbox, revision uint64, issue, changedRef string) error {
	var pairs []struct{ LeftID, RightID string }
	query := `SELECT DISTINCT l.id AS left_id, r.id AS right_id
 FROM pm_task_briefs b JOIN pm_task_profiles t ON t.issue_id=b.issue_id
 JOIN pm_rule_versions l ON l.project_id=t.project_id AND l.scope_id=t.issue_id AND l.state='effective'
 JOIN pm_rule_versions r ON r.project_id=t.project_id AND r.scope_id<>t.issue_id AND r.state='effective'
 AND JSON_CONTAINS(b.source_refs,JSON_QUOTE(r.scope_id))
 WHERE t.project_id=? AND (l.scope_id=? OR r.scope_id=?)`
	args := []any{event.ProjectID, issue, issue}
	if changedRef != "" {
		query += " AND (l.id=? OR r.id=?)"
		args = append(args, changedRef, changedRef)
	}
	if err := tx.Raw(query, args...).Scan(&pairs).Error; err != nil {
		return err
	}
	for _, pair := range pairs {
		var rules []domain.PMRuleVersion
		if err := tx.Where("id IN ?", []string{pair.LeftID, pair.RightID}).Order("id").Find(&rules).Error; err != nil {
			return err
		}
		if len(rules) != 2 {
			return errors.New("missing coordination input")
		}
		a, b := rules[0], rules[1]
		// Untyped rules share their registered name. Typed contracts can use distinct
		// names; their explicit object and field determine comparability.
		if a.Name != b.Name {
			var x, y comparablePMFact
			if !readPMFact(a.Body, &x) || !readPMFact(b.Body, &y) || x.Object == "" || x.Object != y.Object || x.Field == "" || x.Field != y.Field || x.Domain == "" || x.Domain != y.Domain {
				continue
			}
		}
		cmp, err := json.Marshal(comparePMFacts(a, b))
		if err != nil {
			return err
		}
		row := domain.PMCoordinationCheck{ID: authorization.Key(event.ProjectID, a.ID, b.ID), ProjectID: event.ProjectID, EventID: event.ID, TriggerKind: event.Kind, LeftIssue: a.ScopeID, RightIssue: b.ScopeID, LeftRef: a.ID, RightRef: b.ID, Revision: revision, Comparison: string(cmp), CreatedAt: event.CreatedAt}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
			return err
		}
	}
	return nil
}

// A receipt belongs to one check covering both tasks. Return only matched,
// member-visible accounting fields, never the raw provider envelope.
type PMAnalysisUsage struct {
	RequestID    string `json:"-"`
	Input        *int64 `json:"-"`
	Output       *int64 `json:"-"`
	ConnectionID string `json:"connection_id"`
	Model        string `json:"model"`
	TotalTokens  *int64 `json:"total_tokens"`
}

func analysisUsage(row domain.PMCoordinationCheck) *PMAnalysisUsage {
	var receipt struct {
		ID    string `json:"id"`
		Event string `json:"event_id"`
		Check string `json:"check_id"`
		Model string `json:"model"`
		Usage struct {
			Input  *int64 `json:"prompt_tokens"`
			Output *int64 `json:"completion_tokens"`
			Total  *int64 `json:"total_tokens"`
		} `json:"usage"`
	}
	if row.ConnectionID == "" || json.Unmarshal([]byte(row.Receipt), &receipt) != nil || receipt.ID == "" || receipt.Model == "" || receipt.Check != row.ID || receipt.Event != row.EventID {
		return nil
	}
	if receipt.Usage.Total != nil && *receipt.Usage.Total < 0 {
		receipt.Usage.Total = nil
	}
	if receipt.Usage.Input != nil && *receipt.Usage.Input < 0 {
		receipt.Usage.Input = nil
	}
	if receipt.Usage.Output != nil && *receipt.Usage.Output < 0 {
		receipt.Usage.Output = nil
	}
	return &PMAnalysisUsage{RequestID: receipt.ID, Input: receipt.Usage.Input, Output: receipt.Usage.Output, ConnectionID: row.ConnectionID, Model: receipt.Model, TotalTokens: receipt.Usage.Total}
}

type PMCheckView struct {
	Usage *PMAnalysisUsage `json:"usage,omitempty"`
	domain.PMCoordinationCheck
	DecisionID   string                 `json:"decision_id,omitempty"`
	ClosedBundle string                 `json:"closed_bundle,omitempty"`
	Finding      PMComparedSources      `json:"finding"`
	Sources      []domain.PMRuleVersion `json:"sources,omitempty"`
	ModelResult  string                 `json:"model_result,omitempty"`
	Model        json.RawMessage        `json:"model,omitempty"`
}

func (s *PMRepo) checkVisible(actor string, row domain.PMCoordinationCheck) bool {
	return hasPM(s.DB, actor, row.ProjectID, row.ProjectID, "coordination.review") && hasPM(s.DB, actor, row.ProjectID, row.LeftIssue, "task.read") && hasPM(s.DB, actor, row.ProjectID, row.RightIssue, "task.read")
}
func (s *PMRepo) checkView(row domain.PMCoordinationCheck, detail bool) (PMCheckView, error) {
	view := PMCheckView{PMCoordinationCheck: row}
	if err := json.Unmarshal([]byte(row.Comparison), &view.Finding); err != nil {
		return view, err
	}
	if row.ModelState == "completed" {
		var verdict domain.CoordinationVerdict
		if json.Unmarshal([]byte(row.ModelOutput), &verdict) == nil && verdict.ValidFor(row.LeftRef, row.RightRef) {
			view.ModelResult = verdict.Result
		}
	}
	if detail {
		var d domain.PMImpactDecision
		if err := s.DB.Where("check_id=?", row.ID).Limit(1).Find(&d).Error; err != nil {
			return view, err
		}
		view.DecisionID = d.ID
		if d.ID != "" {
			var last domain.PMFixedReview
			if err := s.DB.Where("decision_id=?", d.ID).Order("revision DESC").Limit(1).Find(&last).Error; err != nil {
				return view, err
			}
			if last.ID != "" {
				var count int64
				if err := s.DB.Model(&domain.PMReviewAction{}).Where("bundle_id=? AND kind='close'", last.ID).Count(&count).Error; err != nil {
					return view, err
				}
				if count > 0 {
					view.ClosedBundle = last.ID
				}
			}
		}
		if err := s.DB.Where("project_id=? AND id IN ?", row.ProjectID, []string{row.LeftRef, row.RightRef}).Order("id").Find(&view.Sources).Error; err != nil {
			return view, err
		}
		if len(view.Sources) != 2 {
			return view, pmNotFound
		}
		view.Usage = analysisUsage(row)
		if view.ModelResult != "" {
			view.Model = json.RawMessage(row.ModelOutput)
		}
	}
	return view, nil
}
func (r *PMRepo) CoordinationChecks(actor, issue, id string) (any, error) {
	return r.ReadSnapshot(func(s *PMRepo) (any, error) {
		task, err := s.IssueScope(issue)
		if err != nil {
			return nil, err
		}
		if !hasPM(s.DB, actor, task.ProjectID, task.ProjectID, "coordination.review") || !hasPM(s.DB, actor, task.ProjectID, issue, "task.read") {
			return nil, pmNotFound
		}
		q := s.DB.Where("project_id=? AND (left_issue=? OR right_issue=?)", task.ProjectID, issue, issue)
		return s.visibleChecks(actor, id, q)
	})
}

func (r *PMRepo) ProjectChecks(actor, project, id string) (any, error) {
	return r.ReadSnapshot(func(s *PMRepo) (any, error) {
		if !hasPM(s.DB, actor, project, project, "project.read") || !hasPM(s.DB, actor, project, project, "coordination.review") {
			return nil, pmNotFound
		}
		return s.visibleChecks(actor, id, s.DB.Where("project_id=?", project))
	})
}

func (s *PMRepo) visibleChecks(actor, id string, q *gorm.DB) (any, error) {
	if id != "" {
		var row domain.PMCoordinationCheck
		err := q.First(&row, "id=?", id).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, pmNotFound
		}
		if err != nil {
			return nil, err
		}
		if !s.checkVisible(actor, row) {
			return nil, pmNotFound
		}
		return s.checkView(row, true)
	}
	// Filter both source grants before selecting the newest visible records.
	for _, col := range []string{"left_issue", "right_issue"} {
		q = q.Where("EXISTS (SELECT 1 FROM pm_grants g WHERE g.project_id=pm_coordination_checks.project_id AND g.subject_id=? AND g.resource IN (pm_coordination_checks."+col+",pm_coordination_checks.project_id) AND g.capability='task.read' AND g.state='active' AND (g.expires_at IS NULL OR g.expires_at>UTC_TIMESTAMP(3)))", actor)
	}
	var rows []domain.PMCoordinationCheck
	if err := q.Order("revision DESC,id").Limit(50).Find(&rows).Error; err != nil {
		return nil, err
	}
	views := []PMCheckView{}
	for _, row := range rows {
		if !s.checkVisible(actor, row) {
			continue
		}
		v, err := s.checkView(row, false)
		if err != nil {
			return nil, err
		}
		views = append(views, v)
	}
	return views, nil
}

// The owner opts in to a bounded batch of named facts on a specific task pair.
// FloorRevision excludes checks created before the batch was authorized.
type PMAnalysisBatch struct {
	ID            string    `json:"id"`
	Project       string    `json:"project"`
	Connection    string    `json:"connection"`
	Issues        [2]string `json:"issues"`
	RuleNames     []string  `json:"rule_names"`
	FloorRevision uint64    `json:"floor_revision"`
	Limit         int       `json:"limit"`
}

const PMAnalysisCredential = "coordination:deepseek-flash"

func (s *PMRepo) claimSources(b PMAnalysisBatch, row domain.PMCoordinationCheck) ([]domain.PMRuleVersion, bool, error) {
	var conn domain.PMConnection
	err := s.DB.Where("id=? AND project_id=? AND state='active' AND kind='coordination' AND credential_ref=?", b.Connection, b.Project, PMAnalysisCredential).Take(&conn).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !s.checkVisible(conn.OwnerID, row) || !hasPM(s.DB, conn.OwnerID, b.Project, conn.ID, "connection.use:coordination") {
		return nil, false, nil
	}
	var linked int64
	err = s.DB.Raw(`SELECT COUNT(*) FROM pm_task_briefs WHERE (issue_id=? AND JSON_CONTAINS(source_refs,JSON_QUOTE(?))) OR (issue_id=? AND JSON_CONTAINS(source_refs,JSON_QUOTE(?)))`, row.LeftIssue, row.RightIssue, row.RightIssue, row.LeftIssue).Scan(&linked).Error
	if err != nil || linked == 0 {
		return nil, false, err
	}
	var sources []domain.PMRuleVersion
	err = s.DB.Where("project_id=? AND id IN ? AND state='effective' AND name IN ?", b.Project, []string{row.LeftRef, row.RightRef}, b.RuleNames).Order("id").Find(&sources).Error
	return sources, len(sources) == 2, err
}

func (r *PMRepo) ClaimAnalysis(b PMAnalysisBatch) (*PMCheckView, error) {
	var next *PMCheckView
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		var project domain.PMProject
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&project, "project_id=?", b.Project).Error; err != nil {
			return err
		}
		var used, blocked int64
		usedQuery := tx.Model(&domain.PMCoordinationCheck{}).Where("project_id=? AND batch_id=?", b.Project, b.ID)
		if err := usedQuery.Count(&used).Error; err != nil {
			return err
		}
		if used >= int64(b.Limit) {
			return nil
		}
		if err := usedQuery.Where("model_state<>'completed'").Count(&blocked).Error; err != nil || blocked > 0 {
			return err
		}
		var rows []domain.PMCoordinationCheck
		err := tx.Where("project_id=? AND revision>? AND model_state='' AND left_issue IN ? AND right_issue IN ?", b.Project, b.FloorRevision, b.Issues[:], b.Issues[:]).Order("revision,id").Find(&rows).Error
		if err != nil {
			return err
		}
		s := r.withDB(tx)
		for _, row := range rows {
			refs, ok, err := s.claimSources(b, row)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			view, err := s.checkView(row, false)
			if err != nil {
				return err
			}
			view.Sources = refs
			err = tx.Model(&row).Updates(map[string]any{"model_state": "submitted", "batch_id": b.ID, "connection_id": b.Connection}).Error
			next = &view
			return err
		}
		return nil
	})
	return next, err
}
func (r *PMRepo) FinishAnalysis(b PMAnalysisBatch, id, state, receipt, output string) error {
	return r.DB.Transaction(func(tx *gorm.DB) error {
		var project domain.PMProject
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&project, "project_id=?", b.Project).Error; err != nil {
			return err
		}
		var row domain.PMCoordinationCheck
		if err := tx.Take(&row, "id=? AND project_id=? AND batch_id=? AND connection_id=? AND model_state='submitted'", id, b.Project, b.ID, b.Connection).Error; err != nil {
			return err
		}
		_, ok, err := r.withDB(tx).claimSources(b, row)
		if err != nil {
			return err
		}
		if !ok {
			state = "invalidated"
			output = ""
		}
		return tx.Model(&row).Updates(map[string]any{"model_state": state, "receipt": receipt, "model_output": output}).Error
	})
}
