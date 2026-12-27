package repo

import (
	"encoding/json"
	"time"

	"agentflow/internal/domain"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Participation is an assignment, independent of any permission to read the issue.
type PMParticipation struct {
	ProjectID string `gorm:"primaryKey;size:64"`
	IssueID   string `gorm:"primaryKey;size:64"`
	Member    string `gorm:"primaryKey;size:64"`
}

func (PMParticipation) TableName() string { return "pm_task_participations" }

func changeParticipation(tx *gorm.DB, project, issue, member, decision string, now time.Time) (*AccessEvent, error) {
	if member == "" {
		return nil, pmError(422, "INVALID_SUBJECT")
	}
	var count int64
	if err := tx.Model(&domain.PMSubject{}).Where("id=?", member).Count(&count).Error; err != nil {
		return nil, err
	}
	if count != 1 {
		return nil, pmError(422, "INVALID_SUBJECT")
	}
	row := PMParticipation{project, issue, member}
	if err := tx.Model(&row).Where(&row).Count(&count).Error; err != nil {
		return nil, err
	}
	previous := ""
	if count > 0 {
		previous = "participant"
	}
	next := ""
	switch decision {
	case "assign":
		next = "participant"
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
			return nil, err
		}
	case "remove":
		if err := tx.Delete(&row).Error; err != nil {
			return nil, err
		}
	default:
		return nil, pmError(422, "INVALID_DECISION")
	}
	ids, _ := json.Marshal([]string{issue})
	return &AccessEvent{ProjectID: project, Member: member, Source: "member", Capability: "task.participation", Prior: previous, Subsequent: next, Tasks: ids, At: now}, nil
}

// One row per committed change to a grant's validity. The original term
// remains reconstructible after a later grant updates the mutable binding.
type PMGrantTerm struct {
	EventID   string `gorm:"primaryKey;size:64"`
	BindingID string `gorm:"size:64;index"`
	ExpiresAt *time.Time
}

func (PMGrantTerm) TableName() string { return "pm_grant_terms" }
