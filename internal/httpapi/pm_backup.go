package httpapi

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type pmRecoveryPoint struct {
	CapturedAt time.Time `json:"captured_at"`
	VerifiedAt time.Time `json:"verified_at"`
	Scope      string    `json:"scope"`
}

type pmBackupStatus struct {
	Project      string           `json:"project"`
	Phase        string           `json:"phase"`
	StartedAt    *time.Time       `json:"started_at,omitempty"`
	LastVerified *pmRecoveryPoint `json:"last_verified,omitempty"`
	Freshness    string           `json:"freshness"`
}

func readBackupStatus(directory, project string, now time.Time) pmBackupStatus {
	blank := pmBackupStatus{Project: project, Phase: "none", Freshness: "unverified"}
	id, err := uuid.Parse(project)
	if err != nil || id.String() != project || directory == "" {
		return blank
	}
	data, err := os.ReadFile(filepath.Join(directory, id.String()+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return blank
	}
	invalid := pmBackupStatus{Project: project, Phase: "unknown", Freshness: "unknown"}
	var s pmBackupStatus
	if err != nil || json.Unmarshal(data, &s) != nil || s.Project != project ||
		s.StartedAt == nil || s.StartedAt.IsZero() || s.StartedAt.After(now) {
		return invalid
	}
	if s.Phase != "running" && s.Phase != "failed" && s.Phase != "verified" {
		return invalid
	}
	running := s.Phase == "running"
	if running && now.Sub(*s.StartedAt) > time.Hour {
		s.Phase = "delayed"
	}
	p := s.LastVerified
	if p == nil {
		if s.Phase == "verified" {
			return invalid
		}
		s.Freshness = "unverified"
		return s
	}
	if p.CapturedAt.IsZero() || p.VerifiedAt.Before(p.CapturedAt) || p.VerifiedAt.After(now) || (p.Scope != "settled_tasks" && p.Scope != "live_read_only") {
		return invalid
	}
	if s.Phase == "verified" && p.CapturedAt.Before(*s.StartedAt) || s.Phase != "verified" && p.VerifiedAt.After(*s.StartedAt) {
		return invalid
	}
	s.Freshness = "current"
	if now.Sub(p.CapturedAt) > time.Hour {
		s.Freshness = "overdue"
	}
	return s
}

func (h *pmHandlers) backupStatus(c *gin.Context) {
	project := c.Param("project")
	_, err := h.repo.Authorize(c.GetString("pm_actor"), project, "", project, "member.manage", 0)
	if err != nil {
		pmReply(c, nil, err)
		return
	}
	pmReply(c, readBackupStatus(h.config.BackupStatusDirectory, project, time.Now()), nil)
}
