package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strconv"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// AccessEvent contains only immutable authorization metadata. IDs are local to Source.
type AccessEvent struct {
	ID         string          `json:"id" gorm:"primaryKey;size:64"`
	Source     string          `json:"source" gorm:"size:32"`
	ProjectID  string          `json:"project" gorm:"size:64;index"`
	Actor      string          `json:"actor" gorm:"size:64"`
	Member     string          `json:"member" gorm:"size:64;index"`
	Capability string          `json:"capability" gorm:"size:64"`
	Prior      string          `json:"before" gorm:"size:32"`
	Subsequent string          `json:"after" gorm:"size:32"`
	Tasks      json.RawMessage `json:"tasks" gorm:"type:json"`
	Operation  string          `json:"operation" gorm:"size:64"`
	Revision   uint64          `json:"revision,omitempty"`
	At         time.Time       `json:"at" gorm:"index"`
}

func (AccessEvent) TableName() string { return "project_access_events" }

func recordRosterChange(tx *gorm.DB, project string, actor int64, before, after map[int64]string) error {
	members := map[int64]bool{}
	for id := range before {
		members[id] = true
	}
	for id := range after {
		members[id] = true
	}
	for id := range members {
		if before[id] == after[id] {
			continue
		}
		if reviewRole(before[id]) && !reviewRole(after[id]) {
			watches := tx.Model(&CoordinationWatch{}).Where("project_id=? AND reviewer=?", project, id)
			if err := watches.Session(&gorm.Session{}).Where("state=?", "armed").Update("state", "cancelled").Error; err != nil {
				return err
			}
			if err := watches.Session(&gorm.Session{}).Where("state=?", "running").Update("remaining", 1).Error; err != nil {
				return err
			}
		}
		tasks := []string{}
		if err := tx.Model(&issueRow{}).Where("project_id=? AND assignee_user_id=?", project, id).Order("id").Pluck("id", &tasks).Error; err != nil {
			return err
		}
		payload, err := json.Marshal(tasks)
		if err != nil {
			return err
		}
		event := AccessEvent{ID: uuid.NewString(), Source: "platform", ProjectID: project, Member: strconv.FormatInt(id, 10), Capability: "project.role", Prior: before[id], Subsequent: after[id], Tasks: payload, At: time.Now().UTC()}
		if actor > 0 {
			event.Actor = strconv.FormatInt(actor, 10)
		}
		event.Operation = event.ID
		if err := tx.Create(&event).Error; err != nil {
			return err
		}
	}
	return nil
}

// Stable links come from the deployment's identity authority. Missing links remain unset.
type AccessReportRow struct {
	AccessEvent
	BindingID      string     `json:"bindingId,omitempty"`
	ExpiresAt      *time.Time `json:"expiresAt,omitempty"`
	CompanyProject string     `json:"companyProject,omitempty"`
	CompanyMember  string     `json:"companyMember,omitempty"`
	Outcome        string     `json:"outcome,omitempty"`
	CompanyActor   string     `json:"companyActor,omitempty"`
}

func (r *AnalyticsRepo) AccessHistory(ctx context.Context, memberView bool, journal string) ([]AccessReportRow, error) {
	rows := []AccessReportRow{}
	const columns = "id,source,project_id,actor,member,capability,prior,subsequent,tasks,operation,revision,at"
	query := "SELECT " + columns + ", NULL AS binding_id,NULL AS expires_at, CASE WHEN source='platform' THEN project_id END AS company_project, CASE WHEN source='platform' THEN member END AS company_member, CASE WHEN source='platform' THEN actor END AS company_actor FROM project_access_events"
	if memberView {
		query += " UNION ALL SELECT " + columns + ",binding_id,expires_at,company_project,company_member,company_actor FROM member_access_report"
	}
	if err := r.DB.WithContext(ctx).Raw(query + " ORDER BY at DESC,revision DESC,id").Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("read access events: %w", err)
	}
	// Rebuild the effective timeline from the immutable terms. A replacement before
	// the deadline prevents the old term from producing an expiry event.
	latest := map[string]time.Time{}
	now := time.Now().UTC()
	for _, row := range rows {
		if row.BindingID == "" {
			continue
		}
		next, exists := latest[row.BindingID]
		if row.ExpiresAt != nil && !row.ExpiresAt.After(now) && (!exists || !next.Before(*row.ExpiresAt)) {
			expiry := row
			expiry.ID = "expiry/" + row.ID
			expiry.Prior = "active"
			expiry.Subsequent = "expired"
			expiry.At = *row.ExpiresAt
			expiry.Actor = ""
			expiry.CompanyActor = ""
			expiry.Revision = 0
			expiry.Outcome = "term_expired"
			rows = append(rows, expiry)
		}
		latest[row.BindingID] = row.At
	}
	if journal != "" {
		local, err := r.desktopAccessRows(ctx, journal)
		if err != nil {
			return nil, err
		}
		rows = append(rows, local...)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].At.After(rows[j].At) })
	return rows, nil
}
func (r *AnalyticsRepo) desktopAccessRows(ctx context.Context, path string) ([]AccessReportRow, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("invalid audit journal")
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	defer db.Close()
	data, err := db.QueryContext(ctx, "SELECT id,scope,actor_uid,user_id,login,previous,intended,outcome,at_ms FROM access_operations ORDER BY at_ms DESC")
	if err != nil {
		return nil, err
	}
	defer data.Close()
	var accounts []userRow
	if err := r.DB.WithContext(ctx).Select("id,login_name").Find(&accounts).Error; err != nil {
		return nil, err
	}
	names := map[int64]string{}
	for _, account := range accounts {
		names[account.ID] = account.LoginName
	}
	var rows []AccessReportRow
	for data.Next() {
		var e AccessReportRow
		var scope, login string
		var at, uid, actor int64
		if err := data.Scan(&e.ID, &scope, &actor, &uid, &login, &e.Prior, &e.Subsequent, &e.Outcome, &at); err != nil {
			return nil, err
		}
		e.At = time.UnixMilli(at).UTC()
		e.Source = "desktop"
		e.Operation = e.ID
		e.Capability = "enterprise." + scope
		e.Tasks = json.RawMessage("[]")
		e.Actor = strconv.FormatInt(actor, 10)
		e.Member = strconv.FormatInt(uid, 10)
		if names[uid] == login {
			e.CompanyMember = e.Member
		}
		rows = append(rows, e)
	}
	return rows, data.Err()
}
