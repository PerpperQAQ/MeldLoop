package repo

import (
	"agentflow/internal/domain"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"time"
)

// Admission rechecks the authoritative project fence, execution grant and
// connection on every dequeue/tool admission. No cached grant is accepted.
func (r *PMRepo) Admission(id string) (domain.PMAdmission, error) {
	var a domain.PMAdmission
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		if tx.First(&a, "id = ?", id).Error != nil {
			return pmNotFound
		}
		var p domain.PMProject
		if tx.Clauses(clause.Locking{Strength: "SHARE"}).First(&p, "project_id = ?", a.ProjectID).Error != nil {
			return pmNotFound
		}
		// Refresh after the project lock: revoke may have committed while waiting.
		if e := tx.Clauses(clause.Locking{Strength: "SHARE"}).First(&a, "id = ?", id).Error; e != nil {
			return e
		}
		if a.AuthRevision != p.AuthRevision || (a.State != "queued" && a.State != "prepared" && a.State != "running") {
			return pmError(409, "ADMISSION_INVALIDATED")
		}
		if e := requirePM(tx, a.SubjectID, a.ProjectID, a.IssueID, "task.execute"); e != nil {
			return e
		}
		_, e := (&PMRepo{deps: &deps{DB: tx}}).ResolveConnection(a.SubjectID, a.ConnectionID, "execution", a.ProjectID)
		return e
	})
	return a, err
}

// TransitionAdmission is a control-plane operation. A terminal state requires
// a nonempty evidence reference supplied after real Inspect/Checkpoint checks.
// It never authorizes another process based on generation alone.
func (r *PMRepo) TransitionAdmission(id, from, to, evidence string) error {
	allowed := map[string]map[string]bool{
		"queued":         {"prepared": true, "cancelled": true, "unknown": true},
		"prepared":       {"running": true, "stop_requested": true, "unknown": true, "terminated": true, "isolated": true},
		"running":        {"stop_requested": true, "unknown": true, "terminated": true, "isolated": true},
		"stop_requested": {"unknown": true, "terminated": true, "isolated": true},
		"unknown":        {"terminated": true, "isolated": true},
	}
	if !allowed[from][to] || ((to == "terminated" || to == "isolated") && evidence == "") {
		return pmError(422, "INVALID_TRANSITION")
	}
	if to == "prepared" || to == "running" {
		if _, e := r.Admission(id); e != nil {
			return e
		}
	}
	return r.DB.Transaction(func(tx *gorm.DB) error {
		var a domain.PMAdmission
		if tx.First(&a, "id = ?", id).Error != nil {
			return pmNotFound
		}
		var p domain.PMProject
		if e := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&p, "project_id = ?", a.ProjectID).Error; e != nil {
			return e
		}
		if (to == "prepared" || to == "running") && a.AuthRevision != p.AuthRevision {
			return pmError(409, "ADMISSION_INVALIDATED")
		}
		res := tx.Model(&domain.PMAdmission{}).Where("id = ? AND state = ?", id, from).Updates(map[string]any{"state": to, "updated_at": time.Now().UTC()})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return pmError(409, "ADMISSION_STATE_CHANGED")
		}
		return nil
	})
}
func (r *PMRepo) AdmissionRecord(id string) (domain.PMAdmission, error) {
	var a domain.PMAdmission
	e := r.DB.First(&a, "id = ?", id).Error
	return a, e
}
func (r *PMRepo) PendingStops() ([]domain.PMAdmission, error) {
	a := []domain.PMAdmission{}
	e := r.DB.Where("state = ?", "stop_requested").Find(&a).Error
	return a, e
}

// ReadSnapshot retains all authorization row locks until the caller finishes
// materializing the response. A concurrent revoke cannot commit between an
// authorization check and the associated data read. Nothing is cached.
func (r *PMRepo) ReadSnapshot(read func(*PMRepo) (any, error)) (any, error) {
	var value any
	err := r.DB.Transaction(func(tx *gorm.DB) error { var e error; value, e = read(r.withDB(tx)); return e })
	return value, err
}
