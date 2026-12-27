package repo

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"agentflow/internal/domain"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Each watch accounts for one provider call. An explicitly bounded series may create a successor.
type CoordinationWatch struct {
	ReviewFocus        string          `json:"reviewFocus,omitempty" gorm:"size:32"`
	SeriesID           string          `json:"seriesId,omitempty" gorm:"size:36;index"`
	Remaining          int             `json:"remaining,omitempty"`
	ModelProvider      string          `json:"modelProvider,omitempty" gorm:"size:32"`
	RequestedModel     string          `json:"requestedModel,omitempty" gorm:"size:192"`
	PersonalCredential bool            `json:"-" gorm:"not null;default:false"`
	ID                 string          `json:"id" gorm:"primaryKey;size:36"`
	ProjectID          string          `json:"projectId" gorm:"size:64;index"`
	Reviewer           int64           `json:"reviewer"`
	LeftIssue          string          `json:"leftIssue" gorm:"size:64"`
	RightIssue         string          `json:"rightIssue" gorm:"size:64"`
	Baseline           string          `json:"-" gorm:"size:64"`
	SourceDigest       string          `json:"-" gorm:"size:64"`
	Sources            json.RawMessage `json:"sources,omitempty" gorm:"type:json"`
	State              string          `json:"state" gorm:"size:32;index"`
	Result             json.RawMessage `json:"result,omitempty" gorm:"type:json"`
	Receipt            json.RawMessage `json:"receipt,omitempty" gorm:"type:json"`
	Decision           json.RawMessage `json:"decision,omitempty" gorm:"type:json"`
	CreatedAt          time.Time       `json:"createdAt"`
	UpdatedAt          time.Time       `json:"updatedAt"`
}

func (CoordinationWatch) TableName() string { return "workbench_coordination_watches" }

type WorkbenchCoordinationRepo struct {
	*deps
	issues *IssuesRepo
}
type CoordinationSource struct {
	Ref       string    `json:"ref"`
	Issue     string    `json:"issue"`
	Title     string    `json:"title"`
	Text      string    `json:"text"`
	UpdatedAt time.Time `json:"updatedAt"`
}
type CoordinationMember struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}
type CoordinationTask struct {
	Title      string `json:"title"`
	Acceptance string `json:"acceptance"`
	Owner      int64  `json:"owner"`
	IssueID    string `json:"issueId,omitempty"`
}
type CoordinationDecision struct {
	Closure     *CoordinationClosure `json:"closure,omitempty"`
	Instruction string               `json:"instruction"`
	Tasks       []CoordinationTask   `json:"tasks"`
	By          int64                `json:"by"`
}

var ErrCoordAccess = errors.New("当前账号没有此项目的协调权限")
var ErrCoordStale = errors.New("来源或检查状态已改变，请重新核对")
var ErrCoordInput = errors.New("请核对两项任务、负责人和验收条件")

// Lock the same project row as project membership changes for all write paths.
func (r *WorkbenchCoordinationRepo) access(tx *gorm.DB, project string, actor int64, lock bool) (map[int64]string, string, error) {
	var row projectRow
	q := tx
	if lock {
		q = r.locking(q)
	}
	if err := q.Where("id=?", project).Take(&row).Error; err != nil {
		return nil, "", err
	}
	var p domain.Project
	if err := json.Unmarshal(row.Payload, &p); err != nil {
		return nil, "", err
	}
	if p.ArchivedAt != nil {
		return nil, "", ErrCoordAccess
	}
	roles, err := projectRoles(tx, row)
	if err != nil {
		return nil, "", err
	}
	if actor <= 0 || roles[actor] == "" {
		return nil, "", ErrCoordAccess
	}
	return roles, roles[actor], nil
}
func reviewRole(role string) bool { return role == "owner" || role == "maintainer" }
func (r *WorkbenchCoordinationRepo) reviewer(tx *gorm.DB, p string, a int64) (map[int64]string, error) {
	roles, role, e := r.access(tx, p, a, true)
	if e != nil {
		return nil, e
	}
	if !reviewRole(role) {
		return nil, ErrCoordAccess
	}
	return roles, nil
}

type CoordinationDesk struct {
	Role    string               `json:"role"`
	Members []CoordinationMember `json:"members"`
	Issues  []struct {
		Number    int    `json:"number"`
		ID        string `json:"id"`
		Title     string `json:"title"`
		Status    string `json:"status"`
		Completed bool   `json:"completed" gorm:"-"`
	} `json:"issues"`
	HasRepository bool                `json:"hasRepository"`
	Checks        []CoordinationWatch `json:"checks"`
}

func (r *WorkbenchCoordinationRepo) Desk(p string, a int64) (d CoordinationDesk, err error) {
	err = r.DB.Transaction(func(tx *gorm.DB) error {
		roles, role, e := r.access(tx, p, a, false)
		if e != nil {
			return e
		}
		d.Role = role
		ids := make([]int64, 0, len(roles))
		for id, role := range roles {
			if canAssignProjectIssue(role) {
				ids = append(ids, id)
			}
		}
		var users []userRow
		if e = tx.Select("id,login_name,chinese_name").Where("id IN ?", ids).Order("id").Find(&users).Error; e != nil {
			return e
		}
		for _, u := range users {
			name := u.ChineseName
			if name == "" {
				name = u.LoginName
			}
			d.Members = append(d.Members, CoordinationMember{u.ID, name, roles[u.ID]})
		}
		if e = tx.Raw("SELECT EXISTS(SELECT 1 FROM repositories WHERE project_id = ?)", p).Scan(&d.HasRepository).Error; e != nil {
			return e
		}
		if e = tx.Table("issues").Select("id,number,title,status").Where("project_id=?", p).Order("number DESC,id").Scan(&d.Issues).Error; e != nil {
			return e
		}
		if err := tx.Where("project_id=?", p).Order("created_at DESC,id DESC").Limit(50).Find(&d.Checks).Error; err != nil {
			return err
		}
		// A deleted source or follow-up must disappear from its embedded decision too.
		visible := map[string]bool{}
		for i := range d.Issues {
			issue := &d.Issues[i]
			issue.Completed = (domain.Issue{Status: issue.Status}).Completed()
			visible[issue.ID] = true
		}
		filtered := d.Checks[:0]
		for _, check := range d.Checks {
			if check.visibleWith(visible) && (reviewRole(role) || check.State == "assigned" || check.State == "closed") {
				filtered = append(filtered, check)
			}
		}
		d.Checks = filtered
		return nil
	})
	return
}
func (r *WorkbenchCoordinationRepo) sources(tx *gorm.DB, w CoordinationWatch) ([]CoordinationSource, string, error) {
	var out []CoordinationSource
	h := sha256.New()
	for _, id := range []string{w.LeftIssue, w.RightIssue} {
		var row issueRow
		if e := r.locking(tx).Where("id=? AND project_id=?", id, w.ProjectID).Take(&row).Error; e != nil {
			return nil, "", e
		}
		var i domain.Issue
		if e := json.Unmarshal(row.Payload, &i); e != nil {
			return nil, "", e
		}
		if strings.TrimSpace(i.Description) == "" || len([]rune(i.Description)) > 6000 {
			return nil, "", ErrCoordInput
		}
		b, _ := json.Marshal([]string{id, i.Title, i.Description})
		ref := fmt.Sprintf("%x", sha256.Sum256(b))
		h.Write([]byte(ref))
		out = append(out, CoordinationSource{ref, id, i.Title, i.Description, i.UpdatedAt})
	}
	return out, fmt.Sprintf("%x", h.Sum(nil)), nil
}
func (r *WorkbenchCoordinationRepo) Arm(project string, actor int64, left, right string, route domain.CoordinationRoute) (w CoordinationWatch, err error) {
	return r.ArmSeries(project, actor, left, right, route, 1, "")
}
func (r *WorkbenchCoordinationRepo) ArmSeries(project string, actor int64, left, right string, route domain.CoordinationRoute, budget int, focus string) (w CoordinationWatch, err error) {
	if (focus != "" && focus != "rule_conflict" && focus != "interface_incompatible") || budget < 1 || budget > 8 || left == "" || right == "" || left == right {
		return w, ErrCoordInput
	}
	err = r.DB.Transaction(func(tx *gorm.DB) error {
		if _, e := r.reviewer(tx, project, actor); e != nil {
			return e
		}
		var active int64
		if e := tx.Model(&CoordinationWatch{}).Where("project_id=? AND state IN ?", project, []string{"armed", "running"}).Count(&active).Error; e != nil {
			return e
		}
		if active != 0 {
			return ErrCoordStale
		}
		w = CoordinationWatch{ModelProvider: route.Provider, RequestedModel: route.Model, PersonalCredential: true, ID: uuid.NewString(), ProjectID: project, Reviewer: actor, LeftIssue: left, RightIssue: right, State: "armed"}
		_, digest, e := r.sources(tx, w)
		if e != nil {
			return e
		}
		w.ReviewFocus = focus
		w.Baseline = digest
		if budget > 1 {
			w.SeriesID = w.ID
			w.Remaining = budget
		}
		return tx.Create(&w).Error
	})
	return
}

// The provider times out after 60s. If its process died between claim and
// receipt persistence, keep the unknown outcome visible without resubmitting.
func (r *WorkbenchCoordinationRepo) ExpireInterrupted() error {
	return r.DB.Model(&CoordinationWatch{}).Where("state='running' AND updated_at<?", time.Now().UTC().Add(-3*time.Minute)).Update("state", "unknown").Error
}
func (r *WorkbenchCoordinationRepo) ArmedProjects() ([]string, error) {
	var projects []string
	err := r.DB.Model(&CoordinationWatch{}).Where("state=?", "armed").Distinct().Pluck("project_id", &projects).Error
	return projects, err
}
func (r *WorkbenchCoordinationRepo) Claim(project string) (claimed *CoordinationWatch, err error) {
	var w CoordinationWatch
	e := r.DB.Where("project_id=? AND state='armed'", project).First(&w).Error
	if errors.Is(e, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	err = r.DB.Transaction(func(tx *gorm.DB) error {
		_, accessErr := r.reviewer(tx, project, w.Reviewer)
		if e := r.locking(tx).Where("id=?", w.ID).Take(&w).Error; e != nil {
			return e
		}
		if w.State != "armed" {
			return nil
		}
		if accessErr != nil {
			if !errors.Is(accessErr, ErrCoordAccess) && !errors.Is(accessErr, gorm.ErrRecordNotFound) {
				return accessErr
			}
			return tx.Model(&w).Update("state", "cancelled").Error
		}
		sources, digest, e := r.sources(tx, w)
		if errors.Is(e, gorm.ErrRecordNotFound) || errors.Is(e, ErrCoordInput) {
			return tx.Model(&w).Update("state", "stale").Error
		}
		if e == nil && w.SourceDigest != "" && digest != w.SourceDigest {
			return tx.Model(&w).Update("state", "stale").Error
		}
		if e != nil || digest == w.Baseline {
			return e
		}
		if w.SeriesID != "" {
			var seen int64
			if e = tx.Model(&CoordinationWatch{}).Where("series_id=? AND source_digest=?", w.SeriesID, digest).Count(&seen).Error; e != nil {
				return e
			}
			if seen > 0 {
				return tx.Model(&w).Update("baseline", digest).Error
			}
		}
		w.SourceDigest = digest
		w.Sources, _ = json.Marshal(sources)
		w.State = "running"
		if e = tx.Save(&w).Error; e != nil {
			return e
		}
		claimed = &w
		return nil
	})
	return
}
func (r *WorkbenchCoordinationRepo) Finish(w *CoordinationWatch, state string, receipt, result json.RawMessage) error {
	return r.DB.Transaction(func(tx *gorm.DB) error {
		_, accessErr := r.reviewer(tx, w.ProjectID, w.Reviewer)
		if accessErr != nil && !errors.Is(accessErr, ErrCoordAccess) && !errors.Is(accessErr, gorm.ErrRecordNotFound) {
			return accessErr
		}
		var current CoordinationWatch
		if err := r.locking(tx).Where("id=? AND state='running'", w.ID).Limit(1).Find(&current).Error; err != nil {
			return err
		}
		if current.ID == "" {
			return ErrCoordStale
		}
		if err := tx.Model(&current).Updates(map[string]any{"state": state, "receipt": []byte(receipt), "result": []byte(result)}).Error; err != nil {
			return err
		}
		if current.Remaining <= 1 || current.SeriesID == "" || accessErr != nil || (state != "candidate" && state != "no_conflict_in_coverage") {
			return nil
		}
		next := CoordinationWatch{ReviewFocus: current.ReviewFocus, ID: uuid.NewString(), SeriesID: current.SeriesID, Remaining: current.Remaining - 1, ProjectID: current.ProjectID, Reviewer: current.Reviewer, LeftIssue: current.LeftIssue, RightIssue: current.RightIssue, ModelProvider: current.ModelProvider, RequestedModel: current.RequestedModel, PersonalCredential: current.PersonalCredential, Baseline: current.SourceDigest, State: "armed"}
		return tx.Create(&next).Error
	})
}
func (r *WorkbenchCoordinationRepo) Cancel(p, id string, a int64) error {
	return r.DB.Transaction(func(tx *gorm.DB) error {
		if _, e := r.reviewer(tx, p, a); e != nil {
			return e
		}
		var selected CoordinationWatch
		if e := tx.Where("id=? AND project_id=?", id, p).Take(&selected).Error; e != nil {
			return e
		}
		if selected.SeriesID != "" {
			var current CoordinationWatch
			if e := r.locking(tx).Where("series_id=? AND state IN ?", selected.SeriesID, []string{"armed", "running"}).First(&current).Error; e != nil {
				return e
			}
			if current.State == "running" {
				return tx.Model(&current).Update("remaining", 1).Error
			}
			id = current.ID
		}
		q := tx.Model(&CoordinationWatch{}).Where("id=? AND project_id=? AND state='armed'", id, p).Update("state", "cancelled")
		if q.Error != nil {
			return q.Error
		}
		if q.RowsAffected != 1 {
			return ErrCoordStale
		}
		return nil
	})
}

// Retry only credential failures, for the exact saved versions. A parent
// becomes superseded atomically so repeated clicks cannot spend twice.
func (r *WorkbenchCoordinationRepo) RetryCredential(project, id string, actor int64, route domain.CoordinationRoute) (next CoordinationWatch, err error) {
	err = r.DB.Transaction(func(tx *gorm.DB) error {
		if _, e := r.reviewer(tx, project, actor); e != nil {
			return e
		}
		var previous CoordinationWatch
		if e := r.locking(tx).Where("project_id=? AND id=?", project, id).Take(&previous).Error; e != nil {
			return e
		}
		var receipt struct {
			Error string `json:"error"`
		}
		if previous.State != "failed" || json.Unmarshal(previous.Receipt, &receipt) != nil || (receipt.Error != "credential_unavailable" && receipt.Error != "http_401" && receipt.Error != "http_403" && receipt.Error != "route_changed" && receipt.Error != "http_404") {
			return ErrCoordStale
		}
		_, current, e := r.sources(tx, previous)
		if e != nil {
			return e
		}
		if current != previous.SourceDigest {
			return ErrCoordStale
		}
		var active int64
		if e = tx.Model(&CoordinationWatch{}).Where("project_id=? AND state IN ?", project, []string{"armed", "running"}).Count(&active).Error; e != nil {
			return e
		}
		if active != 0 {
			return ErrCoordStale
		}
		if e = tx.Model(&previous).Update("state", "retried").Error; e != nil {
			return e
		}
		next = CoordinationWatch{ReviewFocus: previous.ReviewFocus, ModelProvider: route.Provider, RequestedModel: route.Model, PersonalCredential: true, ID: uuid.NewString(), ProjectID: project, Reviewer: actor, LeftIssue: previous.LeftIssue, RightIssue: previous.RightIssue, Baseline: previous.Baseline, SourceDigest: current, State: "armed"}
		return tx.Create(&next).Error
	})
	return
}

// Both follow-ups, their assignees and the review decision commit together.
func (r *WorkbenchCoordinationRepo) Confirm(p, id string, a int64, d CoordinationDecision) error {
	if len(d.Tasks) != 2 || strings.TrimSpace(d.Instruction) == "" || len([]rune(d.Instruction)) > 2000 {
		return ErrCoordInput
	}
	r.issues.mu.Lock()
	defer r.issues.mu.Unlock()
	return r.DB.Transaction(func(tx *gorm.DB) error {
		roles, e := r.reviewer(tx, p, a)
		if e != nil {
			return e
		}
		var w CoordinationWatch
		if e = r.locking(tx).Where("project_id=? AND id=?", p, id).Take(&w).Error; e != nil {
			return e
		}
		if w.State != "candidate" {
			return ErrCoordStale
		}
		sources, digest, e := r.sources(tx, w)
		if e != nil {
			return e
		}
		if digest != w.SourceDigest {
			return ErrCoordStale
		}
		var maxNum int
		if e = tx.Model(&issueRow{}).Select("COALESCE(MAX(number),0)").Where("project_id=?", p).Scan(&maxNum).Error; e != nil {
			return e
		}
		d.Closure = nil
		d.By = a
		now := time.Now().UTC()
		for n := range d.Tasks {
			t := &d.Tasks[n]
			t.Title = strings.TrimSpace(t.Title)
			t.Acceptance = strings.TrimSpace(t.Acceptance)
			role := roles[t.Owner]
			if !canAssignProjectIssue(role) || t.Title == "" || len([]rune(t.Title)) > 200 || t.Acceptance == "" || len([]rune(t.Acceptance)) > 2000 {
				return ErrCoordInput
			}
			var u userRow
			if e = tx.Select("id").Where("id=?", t.Owner).Take(&u).Error; e != nil {
				return e
			}
			t.IssueID = uuid.NewString()
			i := domain.Issue{ID: t.IssueID, Number: maxNum + n + 1, ProjectID: p, Title: t.Title, Description: d.Instruction + "\n\n验收条件\n" + t.Acceptance + "\n\n来源任务 " + sources[n].Issue + "\n协调记录 " + id, AssigneeType: "member", AssigneeUserID: t.Owner, Kind: "issue", Source: "local", Status: "todo", Priority: "medium", AutomationState: "ignored", CreatedAt: now, UpdatedAt: now}
			i.AppendOperation(domain.IssueOperation{At: now, ActorUserID: a, Action: "coordination.assign", Detail: "确认协调决定并分派"})
			if e = tx.Table("issues").Create(issueValues(i)).Error; e != nil {
				return e
			}
		}
		raw, _ := json.Marshal(d)
		return tx.Model(&w).Updates(map[string]any{"state": "assigned", "decision": raw}).Error
	})
}

func (w CoordinationWatch) visibleWith(issues map[string]bool) bool {
	if !issues[w.LeftIssue] || !issues[w.RightIssue] {
		return false
	}
	if len(w.Decision) == 0 {
		return w.State != "assigned" && w.State != "closed"
	}
	var decision CoordinationDecision
	if json.Unmarshal(w.Decision, &decision) != nil || (w.State == "assigned" || w.State == "closed") && len(decision.Tasks) != 2 {
		return false
	}
	for _, t := range decision.Tasks {
		if !issues[t.IssueID] {
			return false
		}
	}
	return true
}
