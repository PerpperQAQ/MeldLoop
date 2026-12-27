package repo

import (
	"encoding/json"
	"errors"
	"slices"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/reviewbundle"
	"gorm.io/gorm"
)

var ErrCoordEvidence = errors.New("请核对两项分派的 Git 提交、单项检查及同一版本的组合检查")

// Closure is stored alongside the original confirmed assignment. Only the
// dedicated close operation can populate it, never input to Confirm.
type CoordinationClosure struct {
	Bundle  string            `json:"bundle"`
	Main    string            `json:"main"`
	Commits map[string]string `json:"commits"`
	By      int64             `json:"by"`
	At      time.Time         `json:"at"`
}

// CloseWithBundle reads an artifact from the operator's trusted build registry.
// Project, decision, source versions and both actual follow-ups must all match.
func (r *WorkbenchCoordinationRepo) CloseWithBundle(project, id string, actor int64, registry reviewbundle.Registry, bundle string) error {
	return r.DB.Transaction(func(tx *gorm.DB) error {
		if _, err := r.reviewer(tx, project, actor); err != nil {
			return err
		}
		w, decision, m, err := r.validatedDelivery(tx, project, id, registry, bundle, true)
		if err != nil {
			return err
		}
		c := m.Components
		decision.Closure = &CoordinationClosure{Bundle: bundle, Main: c.Main, Commits: c.Commits, By: actor, At: time.Now().UTC()}
		raw, err := json.Marshal(decision)
		if err != nil {
			return err
		}
		return tx.Model(&w).Updates(map[string]any{"state": "closed", "decision": raw}).Error
	})
}

func (r *WorkbenchCoordinationRepo) validatedDelivery(tx *gorm.DB, project, id string, registry reviewbundle.Registry, bundle string, closing bool) (w CoordinationWatch, decision CoordinationDecision, m reviewbundle.Manifest, err error) {

	if err := r.locking(tx).Where("project_id=? AND id=?", project, id).Take(&w).Error; err != nil {
		return w, decision, m, err
	}
	if w.State != "assigned" {
		return w, decision, m, ErrCoordStale
	}
	sources, digest, err := r.sources(tx, w)
	if err != nil {
		return w, decision, m, err
	}
	if digest != w.SourceDigest {
		return w, decision, m, ErrCoordStale
	}

	if err = json.Unmarshal(w.Decision, &decision); err != nil {
		return w, decision, m, err
	}
	if len(decision.Tasks) != 2 || decision.Tasks[0].IssueID == decision.Tasks[1].IssueID {
		return w, decision, m, ErrCoordEvidence
	}
	m, err = registry.Load(bundle)
	if err != nil {
		return w, decision, m, ErrCoordEvidence
	}
	c := m.Components
	if c.Project != project || c.Decision != id || c.Revision != 1 || !c.MatchesRules(sources[0].Ref, sources[1].Ref) {
		return w, decision, m, ErrCoordEvidence
	}
	// A project-scoped repository ID is required even if the worker serves many projects.
	var repository repositoryRow
	if err = tx.Where("project_id=? AND id=?", project, c.Repository).Take(&repository).Error; err != nil {
		return w, decision, m, err
	}
	var bound domain.Repository
	if err = json.Unmarshal(repository.Payload, &bound); err != nil {
		return w, decision, m, err
	}
	required := map[string]bool{"fullstack": true}
	for _, task := range decision.Tasks {
		var issue issueRow
		if err = r.locking(tx).Where("project_id=? AND id=?", project, task.IssueID).Take(&issue).Error; err != nil {
			return w, decision, m, err
		}
		if bound.Provider == "local" {
			var linked domain.Issue
			if json.Unmarshal(issue.Payload, &linked) != nil || !slices.Contains(linked.EffectiveRepositoryIDs(), bound.ID) {
				return w, decision, m, ErrCoordEvidence
			}
		}
		if !(domain.Issue{Status: issue.Status}).Completed() && (closing || issue.Status != "in_review") {
			return w, decision, m, ErrCoordEvidence
		}
		if !hexDigest(c.Commits[task.IssueID], 40) {
			return w, decision, m, ErrCoordEvidence
		}
		required["task/"+task.IssueID] = true
	}
	for _, check := range m.Checks {
		if check.State != "passed" {
			return w, decision, m, ErrCoordEvidence
		}
		delete(required, check.Name)
	}
	if len(required) > 0 {
		return w, decision, m, ErrCoordEvidence
	}
	return w, decision, m, nil
}

// Read the same evidence and permissions again when the user confirms closure.
func (r *WorkbenchCoordinationRepo) PendingDelivery(project, id string, actor int64, registry reviewbundle.Registry) (bundle string, m reviewbundle.Manifest, err error) {
	err = r.DB.Transaction(func(tx *gorm.DB) error {
		if _, _, e := r.access(tx, project, actor, false); e != nil {
			return e
		}
		var e error
		bundle, e = registry.Pending(project, id)
		if e != nil {
			return ErrCoordEvidence
		}
		_, _, m, e = r.validatedDelivery(tx, project, id, registry, bundle, false)
		return e
	})
	return
}
