package repo

import (
	"agentflow/internal/domain"
	"context"
	"errors"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"time"
)

// ExecutionAccess does not return native content under the general task-read
// capability. The application must call it again before materializing a reply.
func (r *PMRepo) ExecutionAccess(ctx context.Context, actor, id, capability string) (domain.PMAdmission, error) {
	rr := r.withDB(r.DB.WithContext(ctx))
	a, e := rr.AdmissionRecord(id)
	if e != nil {
		return a, pmNotFound
	}
	if _, e = rr.Authorize(actor, a.ProjectID, a.IssueID, a.IssueID, capability, 0); e != nil {
		return domain.PMAdmission{}, e
	}
	return a, nil
}

func (r *PMRepo) RequestExecutionStop(ctx context.Context, actor, id string) error {
	return r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var a domain.PMAdmission
		if tx.First(&a, "id = ?", id).Error != nil {
			return pmNotFound
		}
		var p domain.PMProject
		if e := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&p, "project_id = ?", a.ProjectID).Error; e != nil {
			return e
		}
		if e := requirePM(tx, actor, a.ProjectID, a.IssueID, "task.stop"); e != nil {
			return e
		}
		return tx.Model(&domain.PMAdmission{}).Where("id = ? AND state IN ?", id, []string{"queued", "prepared", "running"}).Updates(map[string]any{"state": "stop_requested", "updated_at": time.Now().UTC()}).Error
	})
}

func (r *PMRepo) ExecutionAdmissions(projects []string) ([]domain.PMAdmission, error) {
	rows := []domain.PMAdmission{}
	e := r.DB.Where("project_id IN ? AND state NOT IN ?", projects, []string{"isolated", "terminated", "cancelled"}).Find(&rows).Error
	return rows, e
}

// PrepareExecution is invoked once by the persistent execution queue after
// dequeue authorization. CAS conflicts are returned; they are never retried.
func (r *PMRepo) PrepareExecution(ctx context.Context, actor, issue, connection, key, text, resume string) (domain.PMAdmission, error) {
	rr := r.withDB(r.DB.WithContext(ctx))
	profile, e := rr.IssueScope(issue)
	if e != nil {
		return domain.PMAdmission{}, e
	}
	p, e := rr.Authorize(actor, profile.ProjectID, issue, issue, "task.execute", 0)
	if e != nil {
		return domain.PMAdmission{}, e
	}
	if _, e = rr.Authorize(actor, profile.ProjectID, issue, issue, "history.read", 0); e != nil {
		return domain.PMAdmission{}, e
	}
	op, e := rr.Mutate(actor, "execution.prepare", issue, key, PMMutation{ExpectedRevision: &p.Revision, ConnectionID: connection, Text: text, Resource: resume}, nil)
	if e != nil {
		return domain.PMAdmission{}, e
	}
	return rr.AdmissionRecord(op.ResultID)
}
func (r *PMRepo) LookupPreparedExecution(ctx context.Context, actor, issue, key string) (*domain.PMAdmission, error) {
	var op domain.PMOperation
	e := r.DB.WithContext(ctx).Where("subject_id = ? AND action = ? AND resource = ? AND idempotency_key = ?", actor, "execution.prepare", issue, key).First(&op).Error
	if errors.Is(e, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	a, e := r.AdmissionRecord(op.ResultID)
	if e != nil {
		return nil, e
	}
	return &a, nil
}
