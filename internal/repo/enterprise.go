package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"agentflow/internal/domain"
	"gorm.io/gorm"
)

// A company is one platform installation. Only reporting fields leave the store.
type CompanyProject struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
type CompanyEmployee struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}
type CompanyTask struct {
	ID           string     `json:"id"`
	Project      string     `json:"project"`
	Title        string     `json:"title"`
	Status       string     `json:"status"`
	Owner        int64      `json:"owner"`
	Participants []int64    `json:"participants"`
	Updated      *time.Time `json:"updated"`
}
type CompanyUsage struct {
	CostUSD        *float64   `json:"costUsd,omitempty"`
	CostStatus     string     `json:"costStatus,omitempty"`
	CacheRead      *int64     `json:"cacheRead,omitempty"`
	CacheWrite     *int64     `json:"cacheWrite,omitempty"`
	Executor       string     `json:"executor,omitempty"`
	ReceiptSeq     int64      `json:"receiptSeq,omitempty"`
	RequestedModel string     `json:"requestedModel,omitempty"`
	RequestID      string     `json:"requestId,omitempty"`
	Outcome        string     `json:"outcome,omitempty"`
	Model          string     `json:"model,omitempty"`
	Connection     string     `json:"connection,omitempty"`
	Related        []string   `json:"related,omitempty"`
	ID             string     `json:"id"`
	Project        string     `json:"project"`
	Task           string     `json:"task"`
	Employee       int64      `json:"employee"`
	At             *time.Time `json:"at"`
	Input          *int64     `json:"input"`
	Output         *int64     `json:"output"`
	Tokens         *int64     `json:"tokens"`
}
type CompanySnapshot struct {
	Projects  []CompanyProject  `json:"projects"`
	Employees []CompanyEmployee `json:"employees"`
	Tasks     []CompanyTask     `json:"tasks"`
	Usage     []CompanyUsage    `json:"usage"`
}

func (r *AnalyticsRepo) CompanyOverview(ctx context.Context) (CompanySnapshot, error) {
	s := CompanySnapshot{[]CompanyProject{}, []CompanyEmployee{}, []CompanyTask{}, []CompanyUsage{}}
	err := r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&projectRow{}).Select("id,name").Order("name,id").Scan(&s.Projects).Error; err != nil {
			return err
		}
		if err := tx.Model(&userRow{}).Select("id,COALESCE(NULLIF(chinese_name,''),login_name) AS name").Where("id > 0").Order("id").Scan(&s.Employees).Error; err != nil {
			return err
		}
		var issues []issueRow
		if err := tx.Model(&issueRow{}).Select("id,project_id,title,status,assignee_user_id,updated_at,JSON_EXTRACT(payload,'$.operations') AS payload").Order("updated_at DESC,id").Find(&issues).Error; err != nil {
			return err
		}
		index := map[string]int{}
		for _, i := range issues {
			t := CompanyTask{ID: i.ID, Project: i.ProjectID, Title: i.Title, Status: i.Status, Updated: i.Updated, Participants: []int64{}}
			if i.AssigneeUserID != nil {
				t.Owner = *i.AssigneeUserID
			}
			var ops []domain.IssueOperation
			if len(i.Payload) > 0 {
				if err := json.Unmarshal(i.Payload, &ops); err != nil {
					return err
				}
			}
			for _, op := range ops {
				t.addParticipant(op.ActorUserID)
			}
			index[t.ID] = len(s.Tasks)
			s.Tasks = append(s.Tasks, t)
		}
		var links []taskRow
		if err := tx.Select("run_id,issue_id").Where("run_id <> ''").Order("created_at,id").Find(&links).Error; err != nil {
			return err
		}
		byRun := map[string]string{}
		for _, l := range links {
			byRun[l.RunID] = l.IssueID
		}
		var runs []runRow
		if err := tx.Select("id,execution_context,usage_json,quota_project_id,created_at").Order("created_at DESC,id").Find(&runs).Error; err != nil {
			return err
		}
		// Attribute a run total only when one final usage frame accounts for the recorded total.
		type finalFrame struct {
			RunID   string
			Seq     int64
			Payload []byte
		}
		frames := map[string][]finalFrame{}
		var finals []finalFrame
		if err := tx.Model(&runTelemetryRow{}).Select("run_id,seq,payload").Where("JSON_EXTRACT(payload,'$.name')=?", "usage.final").Find(&finals).Error; err != nil {
			return err
		}
		for _, f := range finals {
			frames[f.RunID] = append(frames[f.RunID], f)
		}
		for _, run := range runs {
			var binding domain.TelemetryContext
			if len(run.ExecutionContext) > 0 {
				if err := json.Unmarshal(run.ExecutionContext, &binding); err != nil {
					return err
				}
			}
			u := CompanyUsage{ID: run.ID, Project: binding.ProjectID, Task: binding.IssueID, Employee: binding.ResponsibleUserID, At: run.Created}
			if u.Task == "" {
				u.Task = byRun[run.ID]
			}
			if i, ok := index[u.Task]; ok && (u.Project == "" || u.Project == s.Tasks[i].Project) {
				u.Project = s.Tasks[i].Project
				s.Tasks[i].addParticipant(u.Employee)
			} else {
				u.Task = ""
			}
			if u.Project == "" && run.QuotaProjectID != nil {
				u.Project = *run.QuotaProjectID
			}
			if err := readRunUsage(&u, run.UsageJSON); err != nil {
				return err
			}
			if f := frames[run.ID]; len(f) == 1 {
				var event domain.TelemetryEvent
				if err := json.Unmarshal(f[0].Payload, &event); err != nil {
					return err
				}
				if event.Source.Layer == "executor" && (event.Source.Provider == "codex" || event.Source.Provider == "claude-code") && event.Usage != nil {
					u.Executor = event.Source.Provider
					value := event.Usage.TotalTokens
					if value == 0 {
						value = event.Usage.InputTokens + event.Usage.OutputTokens
					}
					if u.Tokens != nil && value == *u.Tokens {
						u.Model = event.ReceiptModel
						u.ReceiptSeq = f[0].Seq
					}
				}
			}
			s.Usage = append(s.Usage, u)
		}
		// The PM module is optional. A coordination receipt covers both issues
		// but is billed once to the project, independently of employee runs.
		if tx.Migrator().HasTable(&domain.PMCoordinationCheck{}) {
			var checks []domain.PMCoordinationCheck
			if err := tx.Select("id,project_id,event_id,left_issue,right_issue,connection_id,receipt,created_at").Where("receipt IS NOT NULL AND receipt <> ''").Order("created_at DESC,id").Find(&checks).Error; err != nil {
				return err
			}
			for _, check := range checks {
				usage := analysisUsage(check)
				entry := CompanyUsage{ID: "check/" + check.ID, Project: check.ProjectID, At: &check.CreatedAt, Employee: -1, Related: []string{check.LeftIssue, check.RightIssue}}
				if usage != nil {
					entry.RequestID = usage.RequestID
					entry.Input = usage.Input
					entry.Output = usage.Output
					entry.Model = usage.Model
					entry.Connection = usage.ConnectionID
					entry.Tokens = usage.TotalTokens
				}
				s.Usage = append(s.Usage, entry)
			}
		}
		var watches []CoordinationWatch
		if err := tx.Select("id,project_id,reviewer,left_issue,right_issue,state,model_provider,requested_model,source_digest,receipt,updated_at").Where("receipt IS NOT NULL OR state = ?", "unknown").Order("updated_at DESC,id").Find(&watches).Error; err != nil {
			return err
		}
		for _, watch := range watches {
			s.Usage = append(s.Usage, desktopAnalysisUsage(watch))
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	return s, err
}
func (t *CompanyTask) addParticipant(id int64) {
	if id <= 0 || id == t.Owner {
		return
	}
	for _, existing := range t.Participants {
		if existing == id {
			return
		}
	}
	t.Participants = append(t.Participants, id)
}

// Keep absent breakdowns distinct from reported zero, including old total-only rows.
func readRunUsage(u *CompanyUsage, raw []byte) error {
	if len(raw) == 0 {
		return nil
	}
	var v struct {
		Input      *int64   `json:"inputTokens"`
		Output     *int64   `json:"outputTokens"`
		Total      *int64   `json:"totalTokens"`
		CacheRead  *int64   `json:"cacheReadTokens"`
		CacheWrite *int64   `json:"cacheWriteTokens"`
		CostUSD    *float64 `json:"costUsd"`
		CostStatus string   `json:"costStatus"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	if (v.CostStatus == "reported" || v.CostStatus == "estimated") && v.CostUSD != nil && *v.CostUSD >= 0 {
		u.CostStatus = v.CostStatus
		u.CostUSD = v.CostUSD
	}
	total := v.Total
	if (total == nil || *total == 0) && v.Input != nil && v.Output != nil && *v.Input >= 0 && *v.Output >= 0 {
		sum := *v.Input + *v.Output
		total = &sum
	}
	if total != nil && (*total > 0 || (*total == 0 && v.CostStatus == "reported")) {
		u.Tokens = total
		u.Input = v.Input
		u.Output = v.Output
		u.CacheRead = v.CacheRead
		u.CacheWrite = v.CacheWrite
	}
	return nil
}

// Each single-use desktop check contributes at most one ledger entry. Leaving
// tokens nil distinguishes an unverified total from an explicit provider zero.
func desktopAnalysisUsage(w CoordinationWatch) CompanyUsage {
	u := CompanyUsage{ID: "desktop-check/" + w.ID, Project: w.ProjectID, Employee: w.Reviewer, At: &w.UpdatedAt, Related: []string{w.LeftIssue, w.RightIssue}, RequestedModel: w.RequestedModel, Connection: w.ModelProvider, Outcome: "unknown"}
	var receipt struct {
		ID       string    `json:"id"`
		Model    string    `json:"model"`
		Check    string    `json:"check_id"`
		Event    string    `json:"event_id"`
		Provider string    `json:"provider"`
		Error    string    `json:"error"`
		Started  time.Time `json:"started_at"`
		Usage    struct {
			Total  *int64 `json:"total_tokens"`
			Input  *int64 `json:"prompt_tokens"`
			Output *int64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(w.Receipt, &receipt) != nil {
		return u
	}
	switch receipt.Error {
	case "credential_unavailable", "route_changed", "request_invalid":
		zero := int64(0)
		u.Tokens = &zero
		u.Outcome = "not_sent"
		return u
	}
	if w.State == "failed" || receipt.Error != "" && w.State != "unknown" {
		u.Outcome = "failed"
	}
	if receipt.Check != w.ID || receipt.Event != w.SourceDigest || receipt.ID == "" || receipt.Model == "" || (w.ModelProvider != "" && receipt.Provider != w.ModelProvider) {
		return u
	}
	if receipt.Usage.Input != nil && *receipt.Usage.Input >= 0 {
		u.Input = receipt.Usage.Input
	}
	if receipt.Usage.Output != nil && *receipt.Usage.Output >= 0 {
		u.Output = receipt.Usage.Output
	}
	u.RequestID = receipt.ID
	u.Model = receipt.Model
	u.Connection = receipt.Provider
	if !receipt.Started.IsZero() {
		u.At = &receipt.Started
	}
	if w.State != "failed" && w.State != "unknown" {
		u.Outcome = "responded"
	}
	if receipt.Usage.Total != nil && *receipt.Usage.Total >= 0 {
		u.Tokens = receipt.Usage.Total
	}
	return u
}
