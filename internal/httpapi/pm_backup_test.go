package httpapi

import (
	"encoding/json"
	"github.com/google/uuid"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPMBackupFreshness(t *testing.T) {
	d := t.TempDir()
	id := uuid.NewString()
	now := time.Now().UTC()
	start := now.Add(-time.Hour)
	end := now.Add(-time.Second)
	write := func(s pmBackupStatus) {
		t.Helper()
		b, e := json.Marshal(s)
		if e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(filepath.Join(d, id+".json"), b, 0600); e != nil {
			t.Fatal(e)
		}
	}
	if v := readBackupStatus(d, id, now); v.Freshness != "unverified" {
		t.Fatal(v)
	}
	s := pmBackupStatus{Project: id, Phase: "verified", StartedAt: &start, LastVerified: &pmRecoveryPoint{CapturedAt: start, VerifiedAt: end, Scope: "settled_tasks"}}
	write(s)
	if v := readBackupStatus(d, id, now); v.Freshness != "current" {
		t.Fatal(v)
	}
	if v := readBackupStatus(d, id, now.Add(time.Nanosecond)); v.Freshness != "overdue" {
		t.Fatal(v)
	}
	s.LastVerified.Scope = "unknown"
	write(s)
	if v := readBackupStatus(d, id, now); v.Freshness != "unknown" || v.LastVerified != nil {
		t.Fatal(v)
	}
	s.LastVerified.Scope = "live_read_only"
	write(s)
	if v := readBackupStatus(d, id, now); v.Freshness != "current" || v.LastVerified.Scope != s.LastVerified.Scope {
		t.Fatal(v)
	}
	s.StartedAt = &now
	s.Phase = "failed"
	write(s)
	if v := readBackupStatus(d, id, now.Add(time.Minute)); v.Freshness != "overdue" || !v.LastVerified.CapturedAt.Equal(start) {
		t.Fatal(v)
	}
	s.Phase = "running"
	write(s)
	if v := readBackupStatus(d, id, now.Add(2*time.Hour)); v.Phase != "delayed" || v.Freshness != "overdue" {
		t.Fatal(v)
	}
	s.Project = uuid.NewString()
	write(s)
	if v := readBackupStatus(d, id, now); v.Freshness != "unknown" || v.LastVerified != nil {
		t.Fatal(v)
	}
}
