package domain

import (
	"strings"
	"time"
)

type CoordinationVerdict struct {
	Result      string   `json:"result"`
	Refs        []string `json:"refs"`
	Explanation string   `json:"explanation"`
}

func (v CoordinationVerdict) ValidFor(a, b string) bool {
	if a == "" || b == "" || a == b || len(v.Refs) != 2 || strings.TrimSpace(v.Explanation) == "" {
		return false
	}
	switch v.Result {
	case "candidate", "no_conflict_in_coverage", "insufficient_information":
		return v.Refs[0] == a && v.Refs[1] == b || v.Refs[0] == b && v.Refs[1] == a
	}
	return false
}

type PMCoordinationCheck struct {
	ID           string    `json:"id" gorm:"primaryKey"`
	ProjectID    string    `json:"project_id"`
	EventID      string    `json:"event_id"`
	TriggerKind  string    `json:"trigger_kind"`
	LeftIssue    string    `json:"left_issue"`
	RightIssue   string    `json:"right_issue"`
	LeftRef      string    `json:"left_ref"`
	RightRef     string    `json:"right_ref"`
	Revision     uint64    `json:"revision"`
	Comparison   string    `json:"-"`
	CreatedAt    time.Time `json:"created_at"`
	BatchID      string    `json:"-"`
	ModelState   string    `json:"model_state,omitempty"`
	ConnectionID string    `json:"-"`
	Receipt      string    `json:"-"`
	ModelOutput  string    `json:"-"`
}

func (PMCoordinationCheck) TableName() string { return "pm_coordination_checks" }
