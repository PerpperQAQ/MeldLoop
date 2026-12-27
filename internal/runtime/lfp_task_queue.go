package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"agentflow/internal/domain"
	"github.com/google/uuid"
)

// Operational task state and the native transcript share the private controller
// persistence boundary. Business identity, grants and writer fencing stay in PMRepo.
type LFPExecutionPreparer interface {
	PrepareExecution(context.Context, string, string, string, string, string, string) (domain.PMAdmission, error)
	LookupPreparedExecution(context.Context, string, string, string) (*domain.PMAdmission, error)
}
type LFPTaskCommand struct {
	LoadedHash       string    `json:"loaded_context_hash,omitempty"`
	LoadedTurnID     string    `json:"loaded_turn_id,omitempty"`
	ContextID        string    `json:"context_id,omitempty"`
	PlannedHash      string    `json:"planned_context_hash,omitempty"`
	ID               string    `json:"id"`
	Key              string    `json:"-"`
	Actor            string    `json:"subject_id"`
	ConnectionID     string    `json:"connection_id"`
	Text             string    `json:"text"`
	PromptHash       string    `json:"prompt_hash"`
	State            string    `json:"state"`
	ExecutionID      string    `json:"execution_id,omitempty"`
	TakeoverFrom     string    `json:"takeover_from,omitempty"`
	WaitForCommandID string    `json:"wait_for_command_id,omitempty"`
	FailureCode      string    `json:"failure_code,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// Separate disk type keeps the idempotency key private without losing it on restart.
type lfpTaskDisk struct {
	IssueID      string           `json:"issue_id"`
	ProjectID    string           `json:"project_id"`
	ConnectionID string           `json:"connection_id"`
	Revision     uint64           `json:"revision"`
	Commands     []lfpCommandDisk `json:"commands"`
}
type lfpCommandDisk struct {
	LFPTaskCommand
	IdempotencyKey string `json:"idempotency_key"`
	BatchID        string `json:"batch_id,omitempty"`
}
type LFPTaskView struct {
	IssueID      string              `json:"issue_id"`
	ProjectID    string              `json:"project_id"`
	ConnectionID string              `json:"connection_id"`
	Revision     uint64              `json:"revision"`
	Commands     []LFPTaskCommand    `json:"commands"`
	Execution    *LFPExecutionRecord `json:"-"`
}
type lfpTaskQueue struct {
	mu         sync.Mutex
	dispatchMu sync.Mutex
	tasks      map[string]*lfpTaskDisk
	cancel     context.CancelFunc
	done       chan struct{}
	broken     bool
}

func (s *LFPExecutionService) loadTaskQueue() error {
	s.queue = &lfpTaskQueue{tasks: map[string]*lfpTaskDisk{}}
	files, e := filepath.Glob(filepath.Join(s.config.Root, "tasks", "*.json"))
	if e != nil {
		return e
	}
	for _, path := range files {
		if privateRegular(path) != nil {
			return ErrLFPUnknown
		}
		raw, e := os.ReadFile(path)
		var task lfpTaskDisk
		if e != nil || json.Unmarshal(raw, &task) != nil || !lfpID.MatchString(task.IssueID) || filepath.Base(path) != task.IssueID+".json" || task.ProjectID == "" || task.ConnectionID == "" {
			return ErrLFPUnknown
		}
		seen := map[string]bool{}
		for i := range task.Commands {
			c := &task.Commands[i]
			c.Key = c.IdempotencyKey
			if !lfpID.MatchString(c.ID) || c.Key == "" || seen[c.Actor+":"+c.Key] || toolHash([]byte(c.Text)) != c.PromptHash || !containsToolString([]string{"queued", "dispatching", "running", "completed", "cancelled", "denied", "unknown", "stopped"}, c.State) {
				return ErrLFPUnknown
			}
			seen[c.Actor+":"+c.Key] = true
			if c.State == "dispatching" || c.State == "running" {
				c.State = "unknown"
				c.FailureCode = "RESTART_REQUIRES_RECONCILIATION"
			}
		}
		s.queue.tasks[task.IssueID] = &task
		if e = s.saveTask(&task); e != nil {
			return e
		}
	}
	return nil
}
func (s *LFPExecutionService) saveTask(t *lfpTaskDisk) error {
	if e := toolSave(filepath.Join(s.config.Root, "tasks", t.IssueID+".json"), t); e != nil {
		s.queue.broken = true
		return e
	}
	return nil
}
func (s *LFPExecutionService) latestExecution(issue string) *LFPExecutionRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	var result *LFPExecutionRecord
	for _, l := range s.sessions {
		r := l.record
		if r.Admission.IssueID == issue && (result == nil || r.Admission.Generation > result.Admission.Generation) {
			c := cloneLFPExecution(r)
			result = &c
		}
	}
	return result
}
func (s *LFPExecutionService) taskAccess(ctx context.Context, actor, issue, capability string) (domain.PMTaskProfile, error) {
	profile, e := s.authority.IssueScope(issue)
	if e != nil {
		return profile, e
	}
	if !containsToolString(s.config.AllowedProjects, profile.ProjectID) || !containsToolString(s.config.AllowedSubjects, actor) {
		return profile, ErrLFPToolDenied
	}
	_, e = s.authority.Authorize(actor, profile.ProjectID, issue, issue, capability, 0)
	return profile, e
}
func (s *LFPExecutionService) Task(ctx context.Context, actor, issue string) (LFPTaskView, error) {
	profile, e := s.taskAccess(ctx, actor, issue, "history.read")
	if e != nil {
		return LFPTaskView{}, e
	}
	s.queue.mu.Lock()
	defer s.queue.mu.Unlock()
	result := LFPTaskView{IssueID: issue, ProjectID: profile.ProjectID, Commands: []LFPTaskCommand{}}
	if task := s.queue.tasks[issue]; task != nil {
		result.ConnectionID = task.ConnectionID
		result.Revision = task.Revision
		for _, c := range task.Commands {
			result.Commands = append(result.Commands, c.LFPTaskCommand)
		}
	}
	result.Execution = s.latestExecution(issue)
	if result.Execution != nil {
		s.mu.Lock()
		err := s.readContextLineage(actor, *result.Execution)
		s.mu.Unlock()
		if err != nil {
			return LFPTaskView{}, err
		}
	}
	if result.Execution != nil && result.ConnectionID == "" {
		result.ConnectionID = result.Execution.Admission.ConnectionID
	}
	return result, nil
}
func (s *LFPExecutionService) Enqueue(ctx context.Context, actor, issue, connection, key, text, takeover string, revision uint64) (LFPTaskCommand, error) {
	return s.EnqueueContext(ctx, actor, issue, connection, key, text, takeover, revision, "")
}
func (s *LFPExecutionService) EnqueueContext(ctx context.Context, actor, issue, connection, key, text, takeover string, revision uint64, contextID string) (LFPTaskCommand, error) {
	var empty LFPTaskCommand
	if key == "" || len(key) > 128 || strings.TrimSpace(text) == "" || len(text) > 16000 {
		return empty, ErrLFPToolDenied
	}
	profile, e := s.taskAccess(ctx, actor, issue, "task.execute")
	if e != nil {
		return empty, e
	}
	if _, e = s.taskAccess(ctx, actor, issue, "history.read"); e != nil {
		return empty, e
	}
	if _, e = s.provider(domain.PMAdmission{SubjectID: actor, ProjectID: profile.ProjectID, IssueID: issue, ConnectionID: connection}); e != nil {
		return empty, e
	}
	s.queue.mu.Lock()
	defer s.queue.mu.Unlock()
	if s.queue.broken {
		return empty, ErrLFPUnknown
	}
	task := s.queue.tasks[issue]
	if task != nil {
		for _, c := range task.Commands {
			if c.Actor == actor && c.Key == key {
				if c.Text != text || c.ConnectionID != connection || c.TakeoverFrom != takeover || c.ContextID != contextID {
					return empty, ErrLFPUnknown
				}
				return c.LFPTaskCommand, nil
			}
		}
		if task.ConnectionID != connection {
			return empty, errors.New("TASK_CONNECTION_BOUND")
		}
		if task.Revision != revision {
			return empty, errors.New("TASK_REVISION_CONFLICT")
		}
	} else {
		if revision != 0 {
			return empty, errors.New("TASK_REVISION_CONFLICT")
		}
		task = &lfpTaskDisk{IssueID: issue, ProjectID: profile.ProjectID, ConnectionID: connection, Commands: []lfpCommandDisk{}}
	}
	if e = s.checkBatch(domain.PMAdmission{SubjectID: actor, ProjectID: profile.ProjectID, IssueID: issue, ConnectionID: connection}); e != nil {
		return empty, e
	}
	latest := s.latestExecution(issue)
	if latest != nil {
		if latest.Admission.ConnectionID != connection {
			return empty, ErrLFPToolDenied
		}
		if latest.Admission.SubjectID != actor && (takeover != latest.Admission.ID || !latest.Contained || latest.State != "contained" || latest.Admission.State != "isolated" || len(latest.Checkpoint) == 0) {
			return empty, errors.New("HANDOFF_REQUIRES_STOP_AND_CHECKPOINT")
		}
	}
	queued := 0
	for _, c := range task.Commands {
		if c.State == "unknown" {
			return empty, ErrLFPUnknown
		}
		if c.State == "queued" {
			queued++
		}
	}
	if queued >= 10 {
		return empty, errors.New("TASK_QUEUE_FULL")
	}
	plan, e := s.resolveContext(actor, issue, contextID)
	if e != nil {
		return empty, e
	}
	now := time.Now().UTC()
	command := LFPTaskCommand{ContextID: plan.ID, PlannedHash: plan.InputHash, ID: uuid.NewString(), Key: key, Actor: actor, ConnectionID: connection, Text: text, PromptHash: toolHash([]byte(text)), State: "queued", TakeoverFrom: takeover, CreatedAt: now, UpdatedAt: now}
	entry := lfpCommandDisk{LFPTaskCommand: command, IdempotencyKey: key}
	if s.batch != nil {
		entry.BatchID = s.batch.id
		if s.taskLimit < 2 {
			entry.WaitForCommandID = s.batchPredecessor(task, actor, entry.BatchID)
		}
	}
	task.Commands = append(task.Commands, entry)
	task.Revision++
	s.queue.tasks[issue] = task
	if e = s.saveTask(task); e != nil {
		return empty, e
	}
	return entry.LFPTaskCommand, nil
}

// With the queue locked, bind work submitted during another task in the
// same actor's serial batch to the last pending command in that batch.
func (s *LFPExecutionService) batchPredecessor(task *lfpTaskDisk, actor, batchID string) string {
	var last *lfpCommandDisk
	for _, other := range s.queue.tasks {
		if other.ProjectID != task.ProjectID || other.ConnectionID != task.ConnectionID {
			continue
		}
		for i := range other.Commands {
			c := &other.Commands[i]
			if c.Actor != actor || c.BatchID != batchID {
				continue
			}
			switch c.State {
			case "queued", "dispatching", "running", "unknown":
				if last == nil || c.CreatedAt.After(last.CreatedAt) || (c.CreatedAt.Equal(last.CreatedAt) && c.ID > last.ID) {
					last = c
				}
			}
		}
	}
	if last == nil {
		return ""
	}
	return last.ID
}

func (s *LFPExecutionService) CancelQueued(ctx context.Context, actor, issue, id string, revision uint64) error {
	if _, e := s.taskAccess(ctx, actor, issue, "task.stop"); e != nil {
		return e
	}
	s.queue.mu.Lock()
	defer s.queue.mu.Unlock()
	t := s.queue.tasks[issue]
	if s.queue.broken || t == nil {
		return ErrLFPUnknown
	}
	if t.Revision != revision {
		return errors.New("TASK_REVISION_CONFLICT")
	}
	for i := range t.Commands {
		c := &t.Commands[i]
		if c.ID == id {
			if c.State == "cancelled" {
				return nil
			}
			if c.State != "queued" {
				return ErrLFPUnknown
			}
			c.State = "cancelled"
			c.UpdatedAt = time.Now().UTC()
			t.Revision++
			return s.saveTask(t)
		}
	}
	return ErrLFPToolDenied
}
func (s *LFPExecutionService) StartQueue() error {
	if _, ok := s.authority.(LFPExecutionPreparer); !ok {
		return errors.New("EXECUTION_PREPARER_REQUIRED")
	}
	s.queue.mu.Lock()
	defer s.queue.mu.Unlock()
	if s.queue.cancel != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.queue.cancel = cancel
	s.queue.done = make(chan struct{})
	go func() {
		defer close(s.queue.done)
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				s.queueTick(ctx)
			}
		}
	}()
	return nil
}
func (s *LFPExecutionService) queueTick(ctx context.Context) {
	// First settle only already-dispatched commands, using original receipts.
	s.queue.mu.Lock()
	if s.queue.broken {
		s.queue.mu.Unlock()
		return
	}
	active := map[string]bool{}
	unresolved := false
	completed := make(map[string]bool)
	var chosen *lfpCommandDisk
	var task *lfpTaskDisk
	ids := make([]string, 0, len(s.queue.tasks))
	for id := range s.queue.tasks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		t := s.queue.tasks[id]
		for i := range t.Commands {
			c := &t.Commands[i]
			if c.State == "running" || c.State == "dispatching" || c.State == "unknown" {
				r := s.executionForCommand(c)
				if r != nil {
					for _, turn := range r.Turns {
						if turn.Key == c.ID {
							if turn.LoadedHash != "" {
								c.LoadedHash = turn.LoadedHash
								c.LoadedTurnID = turn.ID
							}
							if turn.State == "completed" {
								c.State = "completed"
								c.FailureCode = ""
								c.UpdatedAt = time.Now().UTC()
								t.Revision++
								_ = s.saveTask(t)
							} else if r.Contained && r.FailureCode == ErrLFPCheckpointUnavailable.Error() {
								c.State = "denied"
								c.FailureCode = r.FailureCode
								c.UpdatedAt = time.Now().UTC()
								t.Revision++
								_ = s.saveTask(t)
							} else if r.Contained && s.commandProviderKnown(turn) {
								c.State = "stopped"
								c.FailureCode = ""
								c.UpdatedAt = time.Now().UTC()
								t.Revision++
								_ = s.saveTask(t)
							} else if r.Contained && c.State != "unknown" {
								c.State = "unknown"
								c.FailureCode = "BATCH_PROVIDER_RESULT_UNKNOWN"
								c.UpdatedAt = time.Now().UTC()
								t.Revision++
								_ = s.saveTask(t)
							}
						}
					}
				}
				if c.State == "running" || c.State == "dispatching" || c.State == "unknown" {
					active[id] = true
					if c.State == "unknown" {
						unresolved = true
					}
				}
			}
			if c.State == "completed" {
				completed[c.ID] = true
			}
		}
	}
	if unresolved || len(active) >= max(1, s.taskLimit) || s.queue.broken {
		s.queue.mu.Unlock()
		return
	}
	for _, id := range ids {
		if active[id] {
			continue
		}
		t := s.queue.tasks[id]
		for i := range t.Commands {
			c := &t.Commands[i]
			if c.State != "queued" {
				continue
			}
			if (c.WaitForCommandID == "" || completed[c.WaitForCommandID]) && (chosen == nil || c.CreatedAt.Before(chosen.CreatedAt)) {
				chosen = c
				task = t
			}
			break // Keep submission order within this task, including held commands.
		}
	}
	if chosen == nil {
		s.queue.mu.Unlock()
		return
	}
	// Copy before releasing the queue lock; never dispatch from a stale pointer.
	command := *chosen
	issue := task.IssueID
	s.queue.mu.Unlock()
	s.queue.dispatchMu.Lock()
	defer s.queue.dispatchMu.Unlock()
	if ctx.Err() != nil || !s.queueCanDispatch(ctx, issue) {
		return
	}
	if _, e := s.taskAccess(ctx, command.Actor, issue, "task.execute"); e != nil {
		s.queueDeny(issue, command.ID, "EXECUTION_PERMISSION_CHANGED")
		return
	}
	if _, e := s.taskAccess(ctx, command.Actor, issue, "history.read"); e != nil {
		s.queueDeny(issue, command.ID, "HISTORY_PERMISSION_CHANGED")
		return
	}
	profile, e := s.authority.IssueScope(issue)
	if e != nil {
		s.queueDeny(issue, command.ID, "TASK_UNAVAILABLE")
		return
	}
	if _, e = s.provider(domain.PMAdmission{SubjectID: command.Actor, ProjectID: profile.ProjectID, IssueID: issue, ConnectionID: command.ConnectionID}); e != nil {
		s.queueDeny(issue, command.ID, "CONNECTION_PERMISSION_CHANGED")
		return
	}
	if e = s.checkBatch(domain.PMAdmission{SubjectID: command.Actor, ProjectID: profile.ProjectID, IssueID: issue, ConnectionID: command.ConnectionID}); e != nil {
		s.queueDeny(issue, command.ID, e.Error())
		return
	}
	if _, err := s.resolveContext(command.Actor, issue, command.ContextID); err != nil {
		s.queueDeny(issue, command.ID, "TASK_CONTEXT_CHANGED")
		return
	}
	latest := s.latestExecution(issue)
	if latest != nil {
		s.mu.Lock()
		err := s.readContextLineage(command.Actor, *latest)
		s.mu.Unlock()
		if err != nil {
			s.queueDeny(issue, command.ID, "CONTEXT_SOURCE_UNAVAILABLE")
			return
		}
	}
	if latest != nil && latest.Admission.ConnectionID != command.ConnectionID {
		s.queueDeny(issue, command.ID, "CONNECTION_CHANGED")
		return
	}
	if latest != nil && latest.Admission.SubjectID != command.Actor && (command.TakeoverFrom != latest.Admission.ID || !latest.Contained) {
		s.queueDeny(issue, command.ID, "HANDOFF_REQUIRES_STOP_AND_CHECKPOINT")
		return
	}
	s.queue.mu.Lock()
	chosen = nil
	task = s.queue.tasks[issue]
	for i := range task.Commands {
		if task.Commands[i].ID == command.ID && task.Commands[i].State == "queued" {
			chosen = &task.Commands[i]
			break
		}
	}
	if chosen == nil || s.queue.broken {
		s.queue.mu.Unlock()
		return
	}
	chosen.State = "dispatching"
	chosen.UpdatedAt = time.Now().UTC()
	task.Revision++
	if latest != nil {
		chosen.ExecutionID = latest.Admission.ID
	}
	e = s.saveTask(task)
	s.queue.mu.Unlock()
	if e != nil {
		return
	}
	var result LFPExecutionRecord
	if latest != nil && !latest.Contained {
		result, e = s.turnContext(ctx, command.Actor, latest.Admission.ID, command.ID, command.Text, command.ContextID)
	} else {
		resume := ""
		if latest != nil {
			resume = latest.Admission.ID
		}
		e = s.CheckStart(ctx, command.Actor, issue, command.ConnectionID, command.Text, resume)
		if e == nil {
			var a domain.PMAdmission
			a, e = s.authority.(LFPExecutionPreparer).PrepareExecution(ctx, command.Actor, issue, command.ConnectionID, command.ID, command.Text, resume)
			if e == nil {
				result, e = s.startContext(ctx, command.Actor, a.ID, command.ID, command.Text, resume, command.ContextID)
				if e != nil {
					s.CancelUnstarted(a.ID)
				}
			}
		}
	}
	s.queue.mu.Lock()
	defer s.queue.mu.Unlock()
	task = s.queue.tasks[issue]
	for i := range task.Commands {
		c := &task.Commands[i]
		if c.ID == command.ID {
			c.State = "running"
			if !errors.Is(e, ErrLFPCheckpointUnavailable) {
				c.ExecutionID = result.Admission.ID
			}
			if errors.Is(e, ErrLFPCheckpointUnavailable) {
				c.State = "denied"
				c.FailureCode = e.Error()
			} else if e != nil {
				c.State = "unknown"
				c.FailureCode = "DISPATCH_RESULT_REQUIRES_RECONCILIATION"
			}
			c.UpdatedAt = time.Now().UTC()
			task.Revision++
			_ = s.saveTask(task)
			return
		}
	}
}
func (s *LFPExecutionService) executionForCommand(c *lfpCommandDisk) *LFPExecutionRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range s.sessions {
		for _, turn := range l.record.Turns {
			if turn.Key == c.ID {
				r := cloneLFPExecution(l.record)
				return &r
			}
		}
	}
	return nil
}
func (s *LFPExecutionService) commandProviderKnown(t LFPExecutionTurn) bool {
	for _, r := range t.ProviderReceipts {
		if r.State != "completed" {
			return false
		}
	}
	if s.batch != nil && t.BatchRoundID != "" {
		snap, e := s.batch.Snapshot()
		if e != nil {
			return false
		}
		for _, r := range snap.Rounds {
			if r.ID == t.BatchRoundID {
				return r.State == "contained" || r.State == "completed"
			}
		}
		return false
	}
	return true
}
func (s *LFPExecutionService) queueDeny(issue, id, code string) {
	s.queue.mu.Lock()
	defer s.queue.mu.Unlock()
	t := s.queue.tasks[issue]
	for i := range t.Commands {
		c := &t.Commands[i]
		if c.ID == id && c.State == "queued" {
			c.State = "denied"
			c.FailureCode = code
			c.UpdatedAt = time.Now().UTC()
			t.Revision++
			_ = s.saveTask(t)
			return
		}
	}
}
func (s *LFPExecutionService) queueCanDispatch(ctx context.Context, issue string) bool {
	s.mu.Lock()
	live := 0
	var idle *lfpExecutionLive
	var own *lfpExecutionLive
	for _, l := range s.sessions {
		if l.record.Contained {
			continue
		}
		if l.record.Unknown {
			s.mu.Unlock()
			return false
		}
		live++
		if l.record.Admission.IssueID == issue {
			own = l
		} else if !l.busy && l.record.State == "ready" && (idle == nil || l.record.UpdatedAt.Before(idle.record.UpdatedAt)) {
			idle = l
		}
	}
	if own != nil {
		ready := !own.busy && own.record.State == "ready"
		s.mu.Unlock()
		return ready
	}
	if live < max(1, s.taskLimit) {
		s.mu.Unlock()
		return true
	}
	if idle == nil || idle.cancel == nil {
		s.mu.Unlock()
		return false
	}
	idle.record.State = "yielding"
	_ = s.save(idle)
	idle.cancel()
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		return false
	case <-idle.done:
		return true
	}
}

// Reconcile only queries/stops the original owned execution. It never creates a
// replacement admission or sends a model request. Unresolved provider receipts
// keep the command and the shared batch blocked.
func (s *LFPExecutionService) ReconcileTask(ctx context.Context, actor, issue string) error {
	if _, e := s.taskAccess(ctx, actor, issue, "task.stop"); e != nil {
		return e
	}
	if _, e := s.taskAccess(ctx, actor, issue, "history.read"); e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	s.queue.dispatchMu.Lock()
	defer s.queue.dispatchMu.Unlock()
	if r := s.latestExecution(issue); r != nil {
		if e := s.Stop(ctx, actor, r.Admission.ID); e != nil {
			return e
		}
	}
	s.queue.mu.Lock()
	defer s.queue.mu.Unlock()
	task := s.queue.tasks[issue]
	if task == nil {
		return nil
	}
	changed := false
	for i := range task.Commands {
		c := &task.Commands[i]
		if c.State != "unknown" && c.State != "dispatching" && c.State != "running" {
			continue
		}
		r := s.executionForCommand(c)
		if r != nil {
			for _, turn := range r.Turns {
				if turn.Key == c.ID {
					if turn.State == "completed" {
						c.State = "completed"
					} else if r.Contained && s.commandProviderKnown(turn) {
						c.State = "stopped"
					} else {
						return ErrLFPUnknown
					}
				}
			}
		} else {
			a, e := s.authority.(LFPExecutionPreparer).LookupPreparedExecution(ctx, c.Actor, issue, c.ID)
			if e != nil {
				return e
			}
			if a != nil {
				if a.State == "queued" {
					s.CancelUnstarted(a.ID)
					a, e = s.authority.(LFPExecutionPreparer).LookupPreparedExecution(ctx, c.Actor, issue, c.ID)
					if e != nil {
						return e
					}
				}
				if a.State != "cancelled" {
					return ErrLFPUnknown
				}
			}
			c.State = "stopped"
		}
		c.FailureCode = ""
		c.UpdatedAt = time.Now().UTC()
		changed = true
	}
	if changed {
		task.Revision++
		return s.saveTask(task)
	}
	return nil
}

func (s *LFPExecutionService) StopTask(ctx context.Context, actor, issue string) error {
	if _, e := s.taskAccess(ctx, actor, issue, "task.stop"); e != nil {
		return e
	}
	s.queue.dispatchMu.Lock()
	defer s.queue.dispatchMu.Unlock()
	s.queue.mu.Lock()
	if t := s.queue.tasks[issue]; t != nil {
		changed := false
		for i := range t.Commands {
			c := &t.Commands[i]
			if c.State == "queued" {
				c.State = "cancelled"
				c.UpdatedAt = time.Now().UTC()
				changed = true
			}
		}
		if changed {
			t.Revision++
			if e := s.saveTask(t); e != nil {
				s.queue.mu.Unlock()
				return e
			}
		}
	}
	s.queue.mu.Unlock()
	if r := s.latestExecution(issue); r != nil {
		return s.Stop(ctx, actor, r.Admission.ID)
	}
	return nil
}
