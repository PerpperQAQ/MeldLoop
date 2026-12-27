package domain

import "time"

type PMRuleVersion struct {
	ID          string    `json:"id"`
	ProjectID   string    `json:"project_id"`
	ScopeID     string    `json:"scope_id"`
	Name        string    `json:"name"`
	Body        string    `json:"body"`
	PreviousID  string    `json:"previous_id,omitempty"`
	Version     uint64    `json:"version"`
	State       string    `json:"state"`
	AuthorID    string    `json:"author_id"`
	ConfirmedBy string    `json:"confirmed_by,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

func (PMRuleVersion) TableName() string { return "pm_rule_versions" }

type PMTaskBrief struct {
	IssueID    string `gorm:"primaryKey"`
	Acceptance string
	SourceRefs string
}

func (PMTaskBrief) TableName() string { return "pm_task_briefs" }

type PMTaskContext struct {
	ID        string
	ProjectID string
	IssueID   string
	InputHash string
	Payload   string
	CreatedAt time.Time
}

func (PMTaskContext) TableName() string { return "pm_task_contexts" }

type PMSource struct {
	IssueID string `json:"issue_id"`
	Title   string `json:"title"`
}
type PMContextInput struct {
	ProjectID    string          `json:"project_id"`
	ProjectName  string          `json:"project_name"`
	IssueID      string          `json:"issue_id"`
	Goal         string          `json:"goal"`
	Acceptance   string          `json:"acceptance"`
	Rules        []PMRuleVersion `json:"rule_versions"`
	Sources      []PMSource      `json:"source_refs"`
	BaseCommit   *string         `json:"base_commit"`
	AuthRevision uint64          `json:"auth_revision"`
	Missing      []string        `json:"missing"`
}
type PMContextPlan struct {
	ID        string         `json:"id,omitempty"`
	InputHash string         `json:"input_hash"`
	Input     PMContextInput `json:"input"`
}
