package domain

import "time"

type PMImpactDecision struct {
	ID          string    `gorm:"primaryKey" json:"id"`
	ProjectID   string    `json:"project_id"`
	CheckID     string    `json:"check_id"`
	Revision    uint64    `json:"revision"`
	TargetRef   string    `json:"target_ref"`
	HumanActor  string    `json:"human_actor"`
	Instruction string    `json:"instruction"`
	CreatedAt   time.Time `json:"created_at"`
}

func (PMImpactDecision) TableName() string { return "pm_impact_decisions" }

type PMImpactItem struct {
	ID                string `gorm:"primaryKey" json:"id"`
	DecisionID        string `json:"decision_id"`
	IssueID           string `json:"issue_id"`
	Owner             string `json:"owner"`
	RequiredCheck     string `json:"required_check"`
	State             string `json:"state"`
	ChangeRef         string `json:"change_ref,omitempty"`
	ChangeReceipt     string `json:"change_receipt,omitempty"`
	ValidationReceipt string `json:"validation_receipt,omitempty"`
	WaiverReason      string `json:"waiver_reason,omitempty"`
	WaiverReview      string `json:"waiver_review,omitempty"`
	Reviewer          string `json:"reviewer,omitempty"`
}

func (PMImpactItem) TableName() string { return "pm_impact_items" }
