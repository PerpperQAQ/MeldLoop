package domain

import "time"

type PMReminderPolicy struct {
	ProjectID string    `gorm:"primaryKey" json:"project_id"`
	Enabled   bool      `json:"enabled"`
	Reviewer  string    `json:"reviewer"`
	Evidence  string    `json:"evidence"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (PMReminderPolicy) TableName() string { return "pm_reminder_policies" }

type PMMemberReminder struct {
	ID                                                                       string `gorm:"primaryKey"`
	ProjectID, Recipient, IssueID, ContextID, OldRef, NewRef, State, EventID string
	CreatedAt                                                                time.Time
	DeliveredAt                                                              *time.Time
}

func (PMMemberReminder) TableName() string { return "pm_member_reminders" }
