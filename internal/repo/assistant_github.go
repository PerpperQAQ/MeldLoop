package repo

import (
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"strconv"
	"time"
)

// GitHubApproval holds the exact action presented by the tool host. The transcript
// is editable, so it cannot serve as the one-shot write ledger.
type GitHubApproval struct {
	ID        string `gorm:"primaryKey;size:36"`
	UserID    int64
	SessionID string `gorm:"size:191"`
	ProjectID string `gorm:"size:191"`
	Tool      string `gorm:"size:64"`
	Body      string `gorm:"type:text"`
	State     string `gorm:"size:16"`
	Result    string `gorm:"type:text"`
}

func (GitHubApproval) TableName() string { return "assistant_github_approvals" }
func (r *AssistantRepo) CreateGitHubApproval(v GitHubApproval) error {
	v.State = "pending"
	return r.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&v).Error; err != nil {
			return err
		}
		return recordApprovalEvent(tx, v, "", "pending")
	})
}
func (r *AssistantRepo) GitHubApproval(user int64, session, id string) (GitHubApproval, error) {
	var v GitHubApproval
	err := r.DB.Where("id = ? AND user_id = ? AND session_id = ?", id, user, session).Take(&v).Error
	return v, err
}
func (r *AssistantRepo) MoveGitHubApproval(id, from, to, result string) error {
	return r.DB.Transaction(func(tx *gorm.DB) error {
		var v GitHubApproval
		if err := r.locking(tx).Select("id,user_id,project_id,state").Take(&v, "id=?", id).Error; err != nil {
			return err
		}
		if v.State != from {
			return fmt.Errorf("操作状态已更新")
		}
		if err := tx.Model(&v).Updates(map[string]any{"state": to, "result": result}).Error; err != nil {
			return err
		}
		return recordApprovalEvent(tx, v, from, to)
	})
}
func recordApprovalEvent(tx *gorm.DB, v GitHubApproval, from, to string) error {
	if v.ProjectID == "" {
		return nil
	}
	e := AccessEvent{ID: uuid.NewString(), Source: "platform", ProjectID: v.ProjectID, Member: strconv.FormatInt(v.UserID, 10), Capability: "github.approval", Prior: from, Subsequent: to, Tasks: json.RawMessage("[]"), Operation: v.ID, At: time.Now().UTC()}
	if from == "pending" && to == "executing" {
		e.Actor = e.Member
	}
	return tx.Create(&e).Error
}
