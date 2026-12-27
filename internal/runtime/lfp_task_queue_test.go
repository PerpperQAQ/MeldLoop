package runtime

import (
	"agentflow/internal/domain"
	"context"
	"errors"
	"github.com/google/uuid"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

type lfpQueueAuthority struct {
	lfpForwardAuthority
	issue, project               string
	execute, history, connection atomic.Bool
	prepared                     atomic.Int32
}

func (a *lfpQueueAuthority) IssueScope(issue string) (domain.PMTaskProfile, error) {
	if issue != a.issue {
		return domain.PMTaskProfile{}, ErrLFPToolDenied
	}
	return domain.PMTaskProfile{IssueID: issue, ProjectID: a.project}, nil
}
func (a *lfpQueueAuthority) Authorize(actor, project, issue, resource, capability string, rev uint64) (domain.PMProject, error) {
	if project != a.project || issue != a.issue || capability == "history.read" && !a.history.Load() || capability == "task.execute" && !a.execute.Load() {
		return domain.PMProject{}, ErrLFPToolDenied
	}
	return domain.PMProject{ProjectID: project}, nil
}
func (a *lfpQueueAuthority) ResolveConnection(actor, id, purpose, project string) (domain.PMConnection, error) {
	if id != "connection" || !a.connection.Load() {
		return domain.PMConnection{}, ErrLFPToolDenied
	}
	return domain.PMConnection{ID: id, CredentialRef: "credential"}, nil
}
func (a *lfpQueueAuthority) PrepareExecution(context.Context, string, string, string, string, string, string) (domain.PMAdmission, error) {
	a.prepared.Add(1)
	return domain.PMAdmission{}, errors.New("fixture must not dispatch")
}
func (a *lfpQueueAuthority) LookupPreparedExecution(context.Context, string, string, string) (*domain.PMAdmission, error) {
	return nil, nil
}
func lfpQueueFixture(t *testing.T) (*LFPExecutionService, *lfpQueueAuthority) {
	t.Helper()
	root := t.TempDir()
	os.Mkdir(filepath.Join(root, "tasks"), 0700)
	a := &lfpQueueAuthority{issue: uuid.NewString(), project: uuid.NewString()}
	a.execute.Store(true)
	a.history.Store(true)
	a.connection.Store(true)
	s := &LFPExecutionService{config: LFPExecutionConfig{Root: root, AllowedProjects: []string{a.project}, AllowedSubjects: []string{"A", "B"}, Providers: map[string]LFPProviderConfig{"credential": {Model: "model"}}}, authority: a, sessions: map[string]*lfpExecutionLive{}}
	if e := s.loadTaskQueue(); e != nil {
		t.Fatal(e)
	}
	return s, a
}
func TestLFP03QueueDurableIdempotencyAndCancel(t *testing.T) {
	s, a := lfpQueueFixture(t)
	ctx := context.Background()
	c, e := s.Enqueue(ctx, "A", a.issue, "connection", "one", "first", "", 0)
	if e != nil {
		t.Fatal(e)
	}
	replay, e := s.Enqueue(ctx, "A", a.issue, "connection", "one", "first", "", 0)
	if e != nil || replay.ID != c.ID {
		t.Fatal("replay changed", e)
	}
	if _, e = s.Enqueue(ctx, "A", a.issue, "connection", "one", "changed", "", 1); e == nil {
		t.Fatal("key reused")
	}
	if _, e = s.Enqueue(ctx, "A", a.issue, "connection", "two", "second", "", 0); e == nil {
		t.Fatal("stale revision accepted")
	}
	for i := 1; i < 10; i++ {
		view, e := s.Task(ctx, "A", a.issue)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = s.Enqueue(ctx, "A", a.issue, "connection", uuid.NewString(), "queued", "", view.Revision); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = s.Enqueue(ctx, "A", a.issue, "connection", "over", "overflow", "", 10); e == nil {
		t.Fatal("queue overflow")
	}
	if e = s.loadTaskQueue(); e != nil {
		t.Fatal(e)
	}
	view, e := s.Task(ctx, "A", a.issue)
	if e != nil || len(view.Commands) != 10 || view.Commands[0].ID != c.ID {
		t.Fatal("restart lost commands", e)
	}
	if e = s.CancelQueued(ctx, "A", a.issue, c.ID, 0); e == nil {
		t.Fatal("stale cancel accepted")
	}
	if e = s.CancelQueued(ctx, "A", a.issue, c.ID, view.Revision); e != nil {
		t.Fatal(e)
	}
	if e = s.StopTask(ctx, "A", a.issue); e != nil {
		t.Fatal(e)
	}
	view, e = s.Task(ctx, "A", a.issue)
	if e != nil {
		t.Fatal(e)
	}
	for _, c := range view.Commands {
		if c.State != "cancelled" {
			t.Fatal("stop left pending work")
		}
	}
	if a.prepared.Load() != 0 {
		t.Fatal("cancelled work dispatched")
	}
}
func TestLFP03QueueDequeueReauthorizesAndUnknownNeverReplays(t *testing.T) {
	for _, mode := range []string{"execution", "history", "connection", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			s, a := lfpQueueFixture(t)
			ctx := context.Background()
			c, e := s.Enqueue(ctx, "A", a.issue, "connection", "one", "work", "", 0)
			if e != nil {
				t.Fatal(e)
			}
			switch mode {
			case "execution":
				a.execute.Store(false)
			case "history":
				a.history.Store(false)
			case "connection":
				a.connection.Store(false)
			case "unknown":
				task := s.queue.tasks[a.issue]
				task.Commands[0].State = "dispatching"
				if e = s.saveTask(task); e != nil {
					t.Fatal(e)
				}
				if e = s.loadTaskQueue(); e != nil {
					t.Fatal(e)
				}
			}
			s.queueTick(ctx)
			s.queueTick(ctx)
			if a.prepared.Load() != 0 {
				t.Fatal("invalid/unknown command replayed")
			}
			task := s.queue.tasks[a.issue]
			want := "denied"
			if mode == "unknown" {
				want = "unknown"
			}
			if task.Commands[0].State != want || task.Commands[0].ID != c.ID {
				t.Fatal(task.Commands[0].State)
			}
			if mode == "unknown" {
				if e = s.ReconcileTask(ctx, "A", a.issue); e != nil {
					t.Fatal(e)
				}
				if task.Commands[0].State != "stopped" || a.prepared.Load() != 0 {
					t.Fatal("lookup resent instruction")
				}
			}
		})
	}
}
func TestLFP03QueueHandoffAndHistoryAreIndependent(t *testing.T) {
	s, a := lfpQueueFixture(t)
	ctx := context.Background()
	id := uuid.NewString()
	s.sessions[id] = &lfpExecutionLive{record: LFPExecutionRecord{Admission: domain.PMAdmission{ID: id, IssueID: a.issue, ProjectID: a.project, SubjectID: "A", ConnectionID: "connection", State: "running", Generation: 1}, ThreadID: "native-thread", State: "ready", Checkpoint: map[string]string{"file": "hash"}}}
	if _, e := s.Enqueue(ctx, "B", a.issue, "connection", "handoff", "work", id, 0); e == nil {
		t.Fatal("handoff before containment")
	}
	r := &s.sessions[id].record
	r.Contained = true
	r.State = "contained"
	r.Admission.State = "isolated"
	a.history.Store(false)
	if _, e := s.Enqueue(ctx, "B", a.issue, "connection", "handoff", "work", id, 0); e == nil {
		t.Fatal("connection grant implies history")
	}
	a.history.Store(true)
	if _, e := s.Enqueue(ctx, "B", a.issue, "wrong", "handoff", "work", id, 0); e == nil {
		t.Fatal("wrong connection accepted")
	}
	if _, e := s.Enqueue(ctx, "B", a.issue, "connection", "handoff", "work", "older-admission", 0); e == nil {
		t.Fatal("stale checkpoint accepted")
	}
	if _, e := s.Enqueue(ctx, "B", a.issue, "connection", "handoff", "work", id, 0); e != nil {
		t.Fatal(e)
	}
	view, e := s.Task(ctx, "B", a.issue)
	if e != nil || view.Execution.ThreadID != "native-thread" || view.ConnectionID != "connection" {
		t.Fatal("binding lost")
	}
	// Startup freezes an interrupted dispatch; readback never sends inference.
	task := s.queue.tasks[a.issue]
	task.Commands[0].State = "running"
	task.Commands[0].UpdatedAt = time.Now()
	if e = s.saveTask(task); e != nil {
		t.Fatal(e)
	}
	if e = s.loadTaskQueue(); e != nil {
		t.Fatal(e)
	}
	view, e = s.Task(ctx, "B", a.issue)
	if e != nil || view.Commands[0].State != "unknown" || a.prepared.Load() != 0 {
		t.Fatal("restart replay")
	}
}
