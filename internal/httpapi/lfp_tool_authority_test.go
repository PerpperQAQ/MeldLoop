package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func lfpAuthorityAdmission(t *testing.T) (*pmFixture, domain.PMAdmission) {
	t.Helper()
	f, _, conn, _ := lfpBoundaryFixture(t)
	a := lfpQueue(t, f, conn)
	for _, step := range [][2]string{{"queued", "prepared"}, {"prepared", "running"}} {
		if e := f.s.PMRepo.TransitionAdmission(a.ID, step[0], step[1], ""); e != nil {
			t.Fatal(e)
		}
	}
	a, e := f.s.PMRepo.Admission(a.ID)
	if e != nil {
		t.Fatal(e)
	}
	return f, a
}

func TestLFP03ToolAuthorityFreshSnapshot(t *testing.T) {
	for _, kind := range []string{"valid", "queued", "prepared", "generation", "execute-revoked", "execute-expired", "connection-grant-revoked", "connection-expired", "connection-inactive", "wrong-subject", "wrong-issue", "wrong-project", "revision", "stopping", "missing"} {
		t.Run(kind, func(t *testing.T) {
			f, a := lfpAuthorityAdmission(t)
			var q *gorm.DB
			switch kind {
			case "valid":
			case "queued", "prepared":
				q = f.s.DB.Model(&domain.PMAdmission{}).Where("id=?", a.ID).Update("state", kind)
			case "generation":
				q = f.s.DB.Model(&domain.PMAdmission{}).Where("id=?", a.ID).Update("generation", a.Generation+1)
			case "execute-revoked":
				q = f.s.DB.Model(&domain.PMGrant{}).Where("project_id=? AND subject_id=? AND resource=? AND capability='task.execute'", a.ProjectID, a.SubjectID, a.IssueID).Update("state", "revoked")
			case "execute-expired":
				q = f.s.DB.Model(&domain.PMGrant{}).Where("project_id=? AND subject_id=? AND resource=? AND capability='task.execute'", a.ProjectID, a.SubjectID, a.IssueID).Update("expires_at", time.Now().Add(-time.Second))
			case "connection-grant-revoked":
				q = f.s.DB.Model(&domain.PMGrant{}).Where("project_id=? AND subject_id=? AND resource=? AND capability='connection.use:execution'", a.ProjectID, a.SubjectID, a.ConnectionID).Update("state", "revoked")
			case "connection-expired":
				q = f.s.DB.Model(&domain.PMGrant{}).Where("project_id=? AND subject_id=? AND resource=? AND capability='connection.use:execution'", a.ProjectID, a.SubjectID, a.ConnectionID).Update("expires_at", time.Now().Add(-time.Second))
			case "connection-inactive":
				q = f.s.DB.Model(&domain.PMConnection{}).Where("id=?", a.ConnectionID).Update("state", "revoked")
			case "wrong-subject":
				q = f.s.DB.Model(&domain.PMAdmission{}).Where("id=?", a.ID).Update("subject_id", f.actors["B"].id)
			case "wrong-issue":
				q = f.s.DB.Model(&domain.PMAdmission{}).Where("id=?", a.ID).Update("issue_id", "other-issue")
			case "wrong-project":
				q = f.s.DB.Model(&domain.PMConnection{}).Where("id=?", a.ConnectionID).Update("project_id", "other-project")
			case "revision":
				q = f.s.DB.Model(&domain.PMProject{}).Where("project_id=?", a.ProjectID).Update("auth_revision", a.AuthRevision+1)
			case "stopping":
				q = f.s.DB.Model(&domain.PMAdmission{}).Where("id=?", a.ID).Update("state", "stop_requested")
			case "missing":
				a.ID = "missing"
			}
			if q != nil && (q.Error != nil || q.RowsAffected != 1) {
				t.Fatal("fixture mutation", q.Error, q.RowsAffected)
			}
			old, oldErr := f.s.PMRepo.Admission(a.ID)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			fresh, e := f.s.PMRepo.AuthorizeTool(ctx, a.ID)
			allowed := kind == "valid" || kind == "queued" || kind == "prepared" || kind == "generation"
			if (e == nil) != allowed || (oldErr == nil) != allowed {
				t.Fatal("authority decision drift", kind, e, oldErr)
			}
			if allowed && !reflect.DeepEqual(old, fresh) {
				t.Fatal("binding/generation drift", old, fresh)
			}
		})
	}
}

func TestLFP03ToolAuthorityConcurrentRevoke(t *testing.T) {
	f, a := lfpAuthorityAdmission(t)
	tx := f.s.DB.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()
	if e := tx.Exec("SELECT project_id FROM pm_projects WHERE project_id=? FOR UPDATE", a.ProjectID).Error; e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, e := f.s.PMRepo.AuthorizeTool(ctx, a.ID); done <- e }()
	select {
	case e := <-done:
		t.Fatal("project fence bypassed", e)
	case <-time.After(100 * time.Millisecond):
	}
	if e := tx.Model(&domain.PMConnection{}).Where("id=?", a.ConnectionID).Update("state", "revoked").Error; e != nil {
		t.Fatal(e)
	}
	if e := tx.Model(&domain.PMProject{}).Where("project_id=?", a.ProjectID).Update("auth_revision", a.AuthRevision+1).Error; e != nil {
		t.Fatal(e)
	}
	if e := tx.Commit().Error; e != nil {
		t.Fatal(e)
	}
	select {
	case e := <-done:
		if e == nil {
			t.Fatal("stale permission accepted after committed revoke")
		}
	case <-ctx.Done():
		t.Fatal("authority did not finish after project lock released")
	}
}

// Test-only per-operation latency; it never changes DB/server settings or loads
// another project. It demonstrates sensitivity to round trips, not the unique
// cause of the historical observed timeout.
type lfpDelayedPool struct {
	*sql.DB
	latency, commitLatency time.Duration
	operations             atomic.Int32
}

func lfpDelay(ctx context.Context, d time.Duration) error {
	if d == 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (p *lfpDelayedPool) BeginTx(ctx context.Context, o *sql.TxOptions) (gorm.ConnPool, error) {
	p.operations.Add(1)
	if e := lfpDelay(ctx, p.latency); e != nil {
		return nil, e
	}
	tx, e := p.DB.BeginTx(ctx, o)
	if e != nil {
		return nil, e
	}
	return &lfpDelayedTx{tx, p, ctx}, nil
}

type lfpDelayedTx struct {
	*sql.Tx
	pool *lfpDelayedPool
	ctx  context.Context
}

func (t *lfpDelayedTx) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	t.pool.operations.Add(1)
	if e := lfpDelay(ctx, t.pool.latency); e != nil {
		return nil, e
	}
	return t.Tx.QueryContext(ctx, q, args...)
}
func (t *lfpDelayedTx) Commit() error {
	t.pool.operations.Add(1)
	if e := lfpDelay(t.ctx, t.pool.latency+t.pool.commitLatency); e != nil {
		return e
	}
	return t.Tx.Commit()
}
func TestLFP03ToolAuthorityRoundTripBudget(t *testing.T) {
	f, a := lfpAuthorityAdmission(t)
	original := f.s.PMRepo.DB
	pool, e := original.DB()
	if e != nil {
		t.Fatal(e)
	}
	defer func() { f.s.PMRepo.DB = original }()
	rows := []map[string]any{}
	for _, kind := range []string{"legacy", "snapshot", "expires-during-commit"} {
		latency := 170 * time.Millisecond
		commitLatency := time.Duration(0)
		if kind == "expires-during-commit" {
			latency = 0
			commitLatency = 300 * time.Millisecond
			if e := original.Model(&domain.PMGrant{}).Where("project_id=? AND subject_id=? AND resource=? AND capability='task.execute'", a.ProjectID, a.SubjectID, a.IssueID).Update("expires_at", time.Now().Add(200*time.Millisecond)).Error; e != nil {
				t.Fatal(e)
			}
		}
		delay := &lfpDelayedPool{DB: pool, latency: latency, commitLatency: commitLatency}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		db := original.Session(&gorm.Session{NewDB: true, Context: ctx, Logger: logger.Discard})
		db.ConnPool = delay
		db.Statement.ConnPool = delay
		f.s.PMRepo.DB = db
		begin := time.Now()
		var err error
		if kind == "legacy" {
			_, err = f.s.PMRepo.Admission(a.ID)
		} else {
			_, err = f.s.PMRepo.AuthorizeTool(ctx, a.ID)
		}
		elapsed := time.Since(begin)
		rows = append(rows, map[string]any{"kind": kind, "operation_latency_ms": latency.Milliseconds(), "commit_extra_ms": commitLatency.Milliseconds(), "operations": delay.operations.Load(), "elapsed_ms": float64(elapsed.Microseconds()) / 1000, "denied": err != nil, "deadline_exceeded": errors.Is(ctx.Err(), context.DeadlineExceeded)})
		cancel()
		f.s.PMRepo.DB = original
		if kind == "snapshot" && (err != nil || delay.operations.Load() != 4 || elapsed >= time.Second) {
			t.Error("snapshot exceeded unchanged budget", err, elapsed, delay.operations.Load())
		}
		if kind != "snapshot" && err == nil {
			t.Error("deadline/expiry did not fail closed", kind)
		}
	}
	lfpEvidence(t, os.Getenv("LFP02_EVIDENCE_DIR"), "authority-round-trip-budget", rows)
}
