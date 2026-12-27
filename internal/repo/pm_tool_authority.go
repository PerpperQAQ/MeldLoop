package repo

import (
	"context"
	"time"

	"agentflow/internal/domain"
	"gorm.io/gorm"
)

// AuthorizeTool performs fresh locking reads on every call. Lock the project
// first, as mutation and admission-transition transactions do. The subquery in
// the first read only locates that immutable project identity; it does not lock
// the admission. The second read refreshes and locks all authorization rows.
// This halves successful-path round trips without caching grants or extending
// the caller's one-second watchdog deadline.
func (r *PMRepo) AuthorizeTool(ctx context.Context, id string) (domain.PMAdmission, error) {
	var row struct {
		domain.PMAdmission
		ExecuteExpiresAt    *time.Time
		ConnectionExpiresAt *time.Time
	}
	validTime := func() bool {
		now := time.Now().UTC()
		return (row.ExecuteExpiresAt == nil || row.ExecuteExpiresAt.After(now)) &&
			(row.ConnectionExpiresAt == nil || row.ConnectionExpiresAt.After(now))
	}
	err := r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var project domain.PMProject
		q := tx.Raw(`SELECT /* lfp_project_fence */ p.* FROM pm_projects p
   WHERE p.project_id = (SELECT project_id FROM pm_admissions WHERE id = ?)
   FOR SHARE`, id).Scan(&project)
		if q.Error != nil {
			return q.Error
		}
		if q.RowsAffected != 1 {
			return pmNotFound
		}
		q = tx.Raw(`SELECT /* lfp_authorization_snapshot */ a.*,
   execution_grant.expires_at AS execute_expires_at,
   connection_grant.expires_at AS connection_expires_at
   FROM pm_admissions a
   JOIN pm_connections c ON c.id = a.connection_id AND c.project_id = a.project_id AND c.state = 'active'
   JOIN pm_grants execution_grant ON execution_grant.project_id = a.project_id
    AND execution_grant.subject_id = a.subject_id AND execution_grant.resource = a.issue_id
    AND execution_grant.capability = 'task.execute' AND execution_grant.state = 'active'
   JOIN pm_grants connection_grant ON connection_grant.project_id = a.project_id
    AND connection_grant.subject_id = a.subject_id AND connection_grant.resource = a.connection_id
    AND connection_grant.capability = 'connection.use:execution' AND connection_grant.state = 'active'
   WHERE a.id = ? AND a.project_id = ? AND a.auth_revision = ?
    AND a.state IN ('queued', 'prepared', 'running')
   FOR SHARE`, id, project.ProjectID, project.AuthRevision).Scan(&row)
		if q.Error != nil {
			return q.Error
		}
		if q.RowsAffected != 1 || !validTime() {
			return pmError(409, "ADMISSION_INVALIDATED")
		}
		return ctx.Err()
	})
	if err == nil && (ctx.Err() != nil || !validTime()) {
		if ctx.Err() != nil {
			err = ctx.Err()
		} else {
			err = pmError(409, "ADMISSION_INVALIDATED")
		}
	}
	return row.PMAdmission, err
}
