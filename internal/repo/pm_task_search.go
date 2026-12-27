package repo

import (
	"strings"
	"time"
	"unicode/utf8"
)

// PMTaskMatch contains only the identity and title needed to open an authorized task.
type PMTaskMatch struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	ProjectID   string `json:"project_id"`
	ProjectName string `json:"project_name"`
}

func (r *PMRepo) SearchTasks(actor, query string) ([]PMTaskMatch, error) {
	query = strings.TrimSpace(query)
	if query == "" || utf8.RuneCountInString(query) > 128 {
		return nil, pmError(422, "INVALID_TASK_QUERY")
	}
	rows := []PMTaskMatch{}
	// task.read is inherited from the project or granted on an individual task.
	// Apply that predicate before sorting and limiting, including for ID searches.
	err := r.DB.Table("pm_task_profiles AS t").
		Select("i.id, i.title, t.project_id, p.name AS project_name").
		Joins("JOIN issues i ON i.id = CAST(t.issue_id AS BINARY) AND i.project_id = CAST(t.project_id AS BINARY)").
		Joins("JOIN projects p ON p.id = CAST(t.project_id AS BINARY)").
		Where(`EXISTS (SELECT 1 FROM pm_grants g WHERE g.project_id = t.project_id
			AND g.subject_id = ? AND g.capability = 'task.read' AND g.state = 'active'
			AND g.resource IN (t.project_id, t.issue_id) AND (g.expires_at IS NULL OR g.expires_at > ?))`, actor, time.Now().UTC()).
		Where("(LOCATE(?, i.title) > 0 OR LOCATE(?, p.name) > 0 OR i.id = ?)", query, query, query).
		Order("p.name, i.title, i.id").Limit(31).Scan(&rows).Error
	return rows, err
}
