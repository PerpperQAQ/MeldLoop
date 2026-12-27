package domain

import "time"

type PMFixedReview struct {
	ID         string    `json:"id" gorm:"primaryKey"`
	ProjectID  string    `json:"project_id"`
	DecisionID string    `json:"decision_id"`
	Revision   uint64    `json:"revision"`
	CreatedBy  string    `json:"created_by"`
	CreatedAt  time.Time `json:"created_at"`
}

func (PMFixedReview) TableName() string { return "pm_fixed_reviews" }

type PMReviewAction struct {
	ID          string    `json:"id" gorm:"primaryKey"`
	BundleID    string    `json:"bundle_id"`
	Kind        string    `json:"kind"`
	State       string    `json:"state"`
	Actor       string    `json:"actor"`
	Revision    uint64    `json:"revision"`
	Receipt     string    `json:"receipt,omitempty"`
	Signature   string    `json:"signature,omitempty"`
	Target      string    `json:"target,omitempty"`
	EvidenceRef string    `json:"evidence_ref,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

func (PMReviewAction) TableName() string { return "pm_review_actions" }
