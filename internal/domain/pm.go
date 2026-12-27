package domain

import "time"

// PM types reference the existing Project, Issue and AssistantSession records.
// Subject is independent of the legacy user/email identity.
type PMSubject struct {
	ID           string    `json:"id" gorm:"primaryKey;type:char(36)"`
	IdentityHash string    `json:"-" gorm:"type:char(64);uniqueIndex"`
	Issuer       string    `json:"-" gorm:"size:512;not null"`
	Sub          string    `json:"-" gorm:"size:255;not null"`
	DisplayName  string    `json:"display_name" gorm:"size:255"`
	CreatedAt    time.Time `json:"created_at"`
}

func (PMSubject) TableName() string { return "pm_subjects" }

type PMProject struct {
	ProjectID    string `json:"project_id" gorm:"primaryKey;size:64"`
	Revision     uint64 `json:"revision"`
	AuthRevision uint64 `json:"auth_revision"`
}

func (PMProject) TableName() string { return "pm_projects" }

type PMTaskProfile struct {
	IssueID   string `json:"issue_id" gorm:"primaryKey;size:64"`
	ProjectID string `json:"project_id" gorm:"size:64;index"`
	SessionID string `json:"-" gorm:"size:64;uniqueIndex"`
	Output    string `json:"output" gorm:"type:text"`
}

func (PMTaskProfile) TableName() string { return "pm_task_profiles" }

type PMGrant struct {
	ID          string     `json:"id" gorm:"primaryKey;type:char(36)"`
	ProjectID   string     `json:"project_id" gorm:"size:64;index"`
	SubjectID   string     `json:"subject_id" gorm:"type:char(36);index"`
	Resource    string     `json:"resource" gorm:"size:64"`
	Capability  string     `json:"capability" gorm:"size:64"`
	BindingHash string     `json:"-" gorm:"type:char(64);uniqueIndex"`
	State       string     `json:"state" gorm:"size:32"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

func (PMGrant) TableName() string { return "pm_grants" }

type PMHistoryRequest struct {
	ID          string    `json:"id" gorm:"primaryKey;type:char(36)"`
	ProjectID   string    `json:"project_id" gorm:"size:64;index"`
	IssueID     string    `json:"issue_id" gorm:"size:64"`
	SubjectID   string    `json:"subject_id" gorm:"type:char(36)"`
	BindingHash string    `json:"-" gorm:"type:char(64);uniqueIndex"`
	State       string    `json:"state" gorm:"size:32"`
	CreatedAt   time.Time `json:"created_at"`
}

func (PMHistoryRequest) TableName() string { return "pm_history_requests" }

type PMConnection struct {
	ID            string `json:"id" gorm:"primaryKey;type:char(36)"`
	ProjectID     string `json:"project_id" gorm:"size:64;index"`
	OwnerID       string `json:"owner_id" gorm:"type:char(36)"`
	Name          string `json:"name" gorm:"size:128"`
	Kind          string `json:"kind" gorm:"size:32"`
	CredentialRef string `json:"-" gorm:"size:255"`
	State         string `json:"state" gorm:"size:32"`
}

func (PMConnection) TableName() string { return "pm_connections" }

type PMOperation struct {
	ID             string    `json:"id" gorm:"primaryKey;type:char(36)"`
	ProjectID      string    `json:"project_id" gorm:"size:64;index"`
	SubjectID      string    `json:"subject_id" gorm:"type:char(36)"`
	Action         string    `json:"action" gorm:"size:64"`
	Resource       string    `json:"resource" gorm:"size:64"`
	ReadCapability string    `json:"-" gorm:"size:64"`
	ScopeHash      string    `json:"-" gorm:"type:char(64);uniqueIndex:pm_operation_key"`
	IdempotencyKey string    `json:"-" gorm:"size:128;uniqueIndex:pm_operation_key"`
	RequestHash    string    `json:"-" gorm:"type:char(64)"`
	ResultID       string    `json:"result_id" gorm:"size:64"`
	Revision       uint64    `json:"revision"`
	State          string    `json:"state" gorm:"size:32"`
	CreatedAt      time.Time `json:"created_at"`
}

func (PMOperation) TableName() string { return "pm_operations" }

type PMAudit struct {
	ID          string    `json:"id" gorm:"primaryKey;type:char(36)"`
	OperationID string    `json:"operation_id" gorm:"type:char(36);uniqueIndex"`
	ProjectID   string    `json:"project_id" gorm:"size:64;index"`
	SubjectID   string    `json:"subject_id" gorm:"type:char(36)"`
	Action      string    `json:"action" gorm:"size:64"`
	CreatedAt   time.Time `json:"created_at"`
}

func (PMAudit) TableName() string { return "pm_audits" }

type PMOutbox struct {
	ID           string    `json:"id" gorm:"primaryKey;type:char(36)"`
	OperationID  string    `json:"operation_id" gorm:"type:char(36);uniqueIndex"`
	ProjectID    string    `json:"project_id" gorm:"size:64;index"`
	Kind         string    `json:"kind" gorm:"size:64"`
	AuthRevision uint64    `json:"auth_revision"`
	CreatedAt    time.Time `json:"created_at"`
}

func (PMOutbox) TableName() string { return "pm_outbox" }

// PMAdmission is a durable internal intent. Reauthorization is mandatory at
// dequeue and before tool execution. unknown never permits a replacement writer.
type PMAdmission struct {
	ID           string    `json:"id" gorm:"primaryKey;type:char(36)"`
	ProjectID    string    `json:"project_id" gorm:"size:64;index"`
	IssueID      string    `json:"issue_id" gorm:"size:64;index"`
	SubjectID    string    `json:"subject_id" gorm:"type:char(36)"`
	ConnectionID string    `json:"connection_id" gorm:"type:char(36)"`
	AuthRevision uint64    `json:"auth_revision"`
	Generation   uint64    `json:"generation"`
	State        string    `json:"state" gorm:"size:32"`
	UpdatedAt    time.Time `json:"updated_at"`
}

func (PMAdmission) TableName() string { return "pm_admissions" }

// PMCatalog is a CAS parent for workspace and personal connection creation.
type PMCatalog struct {
	ID       string `json:"id" gorm:"primaryKey;size:64"`
	Revision uint64 `json:"revision"`
}

func (PMCatalog) TableName() string { return "pm_catalogs" }
