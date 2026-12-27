package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"agentflow/internal/domain"
)

type LFPExecutionAuthority interface {
	LFPToolAuthority
	AdmissionRecord(string) (domain.PMAdmission, error)
	TransitionAdmission(string, string, string, string) error
	ResolveConnection(string, string, string, string) (domain.PMConnection, error)
	ExecutionAccess(context.Context, string, string, string) (domain.PMAdmission, error)
	RequestExecutionStop(context.Context, string, string) error
	IssueScope(string) (domain.PMTaskProfile, error)
	Authorize(string, string, string, string, string, uint64) (domain.PMProject, error)
	ExecutionAdmissions([]string) ([]domain.PMAdmission, error)
}
type LFPProviderConfig struct {
	URL             string `json:"url"`
	ProxyURL        string `json:"proxy_url,omitempty"`
	KeyFile         string `json:"key_file"`
	ChatGPTAuthFile string `json:"chatgpt_auth_file,omitempty"`
	AccountHash     string `json:"account_hash,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	Model           string `json:"model"`
	MaxRequests     int    `json:"max_requests"`
	// External providers require a separate explicit configuration and budget.
	AllowExternal bool `json:"allow_external"`
}
type LFPExecutionConfig struct {
	Root               string                       `json:"root"`
	Docker             string                       `json:"docker"`
	AllowedProjects    []string                     `json:"allowed_projects"`
	AllowedSubjects    []string                     `json:"allowed_subjects"`
	Providers          map[string]LFPProviderConfig `json:"providers"`
	TurnTimeoutSeconds int                          `json:"turn_timeout_seconds"`
	Batch              *LFPBatchConfig              `json:"batch,omitempty"`
	WorkspaceSeeds     map[string]LFPWorkspaceSeed  `json:"workspace_seeds,omitempty"`
	LongTestCommands   []string                     `json:"long_test_commands,omitempty"`
}
type LFPWorkspaceSeed struct {
	Directory string `json:"directory"`
	Digest    string `json:"digest"`
}

type LFPExecutionTurn struct {
	ContextID        string               `json:"context_id,omitempty"`
	LoadedHash       string               `json:"loaded_context_hash,omitempty"`
	SentInputHash    string               `json:"sent_input_hash,omitempty"`
	Key              string               `json:"key"`
	PromptHash       string               `json:"prompt_hash"`
	ID               string               `json:"id"`
	State            string               `json:"state"`
	Output           string               `json:"output"`
	ProviderRequests int                  `json:"provider_requests"`
	ProviderReceipts []LFPProviderReceipt `json:"provider_receipts"`
	DeadlineAt       time.Time            `json:"deadline_at,omitempty"`
	BatchRoundID     string               `json:"batch_round_id,omitempty"`
}
type LFPProviderReceipt struct {
	State          string                 `json:"state"`
	Status         int                    `json:"status"`
	ResponseHash   string                 `json:"response_hash"`
	Usage          json.RawMessage        `json:"usage,omitempty"`
	BatchRequestID string                 `json:"batch_request_id,omitempty"`
	SentConfirmed  bool                   `json:"sent_confirmed"`
	Diagnostic     *LFPProviderDiagnostic `json:"diagnostic,omitempty"`
}
type LFPExecutionRecord struct {
	Admission   domain.PMAdmission `json:"admission"`
	Model       LFPModelObject     `json:"model"`
	ThreadID    string             `json:"thread_id"`
	State       string             `json:"state"`
	ResumeFrom  string             `json:"resume_from,omitempty"`
	Turns       []LFPExecutionTurn `json:"turns"`
	Contained   bool               `json:"contained"`
	Unknown     bool               `json:"unknown"`
	FailureCode string             `json:"failure_code,omitempty"`
	Checkpoint  map[string]string  `json:"checkpoint,omitempty"`
	SeedDigest  string             `json:"seed_digest,omitempty"`
	UpdatedAt   time.Time          `json:"updated_at"`
}
type lfpExecutionLive struct {
	containMu  sync.Mutex
	record     LFPExecutionRecord
	model      *lfpModelLive
	tools      *LFPToolDockerExecutor
	cancel     context.CancelFunc
	done       chan struct{}
	turnCancel context.CancelFunc
	busy       bool
	ctx        context.Context
	turnDone   chan struct{}
}
type LFPExecutionService struct {
	taskLimit  int // Zero uses the original single-task capacity.
	toolInitMu sync.Mutex
	mu         sync.Mutex
	config     LFPExecutionConfig
	authority  LFPExecutionAuthority
	transport  *LFPModelTransport
	lock       *os.File
	sessions   map[string]*lfpExecutionLive
	closed     bool
	batch      *LFPBatchLedger
	queue      *lfpTaskQueue
}

func NewLFPExecutionService(c LFPExecutionConfig, a LFPExecutionAuthority) (*LFPExecutionService, error) {
	if a == nil || len(c.AllowedProjects) == 0 || len(c.AllowedSubjects) == 0 || len(c.Providers) == 0 || c.TurnTimeoutSeconds < 1 || c.TurnTimeoutSeconds > 120 {
		return nil, ErrLFPToolDenied
	}
	t, e := NewLFPModelTransport(c.Root, c.Docker)
	if e != nil {
		return nil, e
	}
	taskLimit := 1
	var batch *LFPBatchLedger
	if c.Batch != nil {
		batch, e = OpenLFPBatch(c.Batch.Directory, c.Batch.ID)
		if e != nil {
			return nil, e
		}
		snapshot, e := batch.Snapshot()
		if e != nil {
			return nil, e
		}
		taskLimit = max(1, snapshot.Spec.MaxActiveTasks)
		if _, ok := snapshot.Spec.Participants[c.Batch.Participant]; !ok {
			return nil, ErrLFPBudget
		}
	}
	for _, p := range c.Providers {
		if _, e := lfpProviderTransport(p); e != nil {
			return nil, e
		}
		u, e := url.Parse(p.URL)
		if e != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || p.Model == "" || p.MaxRequests < 1 || p.MaxRequests > 64 {
			return nil, ErrLFPToolDenied
		}
		if p.ChatGPTAuthFile != "" {
			if p.URL != lfpChatGPTResponsesURL || !p.AllowExternal || p.KeyFile != "" || !filepath.IsAbs(p.ChatGPTAuthFile) || len(p.AccountHash) != 64 {
				return nil, ErrLFPToolDenied
			}
		} else if u.Path != "/v1/responses" || !filepath.IsAbs(p.KeyFile) || p.AccountHash != "" {
			return nil, ErrLFPToolDenied
		}
		if p.AllowExternal {
			if u.Scheme != "https" || batch == nil || p.MaxRequests > 8 {
				return nil, ErrLFPToolDenied
			}
		} else if u.Scheme != "http" || net.ParseIP(u.Hostname()) == nil || !net.ParseIP(u.Hostname()).IsLoopback() {
			return nil, ErrLFPToolDenied
		}
	}
	f, e := os.OpenFile(filepath.Join(c.Root, "controller.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, errors.New("EXECUTION_CONTROLLER_ALREADY_RUNNING")
	}
	s := &LFPExecutionService{taskLimit: taskLimit, config: c, authority: a, transport: t, lock: f, sessions: map[string]*lfpExecutionLive{}, batch: batch}
	for _, dir := range []string{"records", "native", "checkpoints", "tools", "router", "tasks"} {
		if e = os.MkdirAll(filepath.Join(c.Root, dir), 0700); e != nil {
			s.releaseLock()
			return nil, e
		}
	}
	files, e := filepath.Glob(filepath.Join(c.Root, "records", "*.json"))
	if e != nil {
		s.releaseLock()
		return nil, e
	}
	for _, file := range files {
		var r LFPExecutionRecord
		b, e := os.ReadFile(file)
		if e != nil || json.Unmarshal(b, &r) != nil || !lfpID.MatchString(r.Admission.ID) || filepath.Base(file) != r.Admission.ID+".json" {
			s.releaseLock()
			return nil, ErrLFPUnknown
		}
		s.sessions[r.Admission.ID] = &lfpExecutionLive{record: r}
	}
	if e = s.loadTaskQueue(); e != nil {
		s.releaseLock()
		return nil, e
	}
	return s, nil
}
func (s *LFPExecutionService) releaseLock() {
	if s.lock != nil {
		_ = syscall.Flock(int(s.lock.Fd()), syscall.LOCK_UN)
		_ = s.lock.Close()
		s.lock = nil
	}
}
func (s *LFPExecutionService) save(l *lfpExecutionLive) error {
	l.record.UpdatedAt = time.Now().UTC()
	return toolSave(filepath.Join(s.config.Root, "records", l.record.Admission.ID+".json"), l.record)
}
func (s *LFPExecutionService) allowed(a domain.PMAdmission) bool {
	return containsToolString(s.config.AllowedProjects, a.ProjectID) && containsToolString(s.config.AllowedSubjects, a.SubjectID)
}
func (s *LFPExecutionService) authorize(ctx context.Context, a domain.PMAdmission) error {
	now, e := s.authority.AuthorizeTool(ctx, a.ID)
	if e != nil || now.ID != a.ID || now.SubjectID != a.SubjectID || now.ConnectionID != a.ConnectionID || now.Generation != a.Generation || now.AuthRevision != a.AuthRevision || !s.allowed(now) {
		return ErrLFPToolDenied
	}
	// All native turns can expose prior conversation, independently of task access.
	_, e = s.authority.ExecutionAccess(ctx, a.SubjectID, a.ID, "history.read")
	return e
}
func (s *LFPExecutionService) provider(a domain.PMAdmission) (LFPProviderConfig, error) {
	conn, e := s.authority.ResolveConnection(a.SubjectID, a.ConnectionID, "execution", a.ProjectID)
	if e != nil {
		return LFPProviderConfig{}, e
	}
	p, ok := s.config.Providers[conn.CredentialRef]
	if !ok {
		return p, errors.New("CONNECTION_PROVIDER_UNCONFIGURED")
	}
	return p, nil
}
func (s *LFPExecutionService) newTools() (*LFPToolDockerExecutor, error) {
	s.toolInitMu.Lock()
	defer s.toolInitMu.Unlock()
	return NewLFPToolDockerExecutor(LFPToolDockerConfig{Root: filepath.Join(s.config.Root, "tools"), Docker: s.config.Docker, Image: LFPToolImage}, s.authority)
}

// Called with s.mu held, including when the writer is inserted in startContext.
func (s *LFPExecutionService) hasStartSlot(issue string, allowExisting bool) bool {
	live := 0
	for _, l := range s.sessions {
		if l.record.Contained {
			continue
		}
		if l.record.Admission.IssueID == issue && allowExisting {
			// The prepare operation can be an idempotent retry of this writer.
			continue
		}
		if l.record.Unknown || l.record.Admission.IssueID == issue {
			return false
		}
		live++
	}
	return live < max(1, s.taskLimit)
}

var ErrLFPCheckpointUnavailable = errors.New("RESUME_CHECKPOINT_UNAVAILABLE")

// The manifest belongs to a stopped writer. Verify outside the service lock so
// other tasks can still stop or report progress while a large snapshot is read.
func verifyResumeCheckpoint(path string, expected map[string]string) error {
	got, err := lfpTreeHash(path)
	if err == nil && equalLFPHashes(got, expected) {
		for name := range got {
			if strings.HasPrefix(filepath.ToSlash(name), "native/") {
				return nil
			}
		}
	}
	return ErrLFPCheckpointUnavailable
}

func (s *LFPExecutionService) CheckStart(ctx context.Context, actor, issue, connection, text, resume string) error {
	if strings.TrimSpace(text) == "" || len(text) > 16000 {
		return ErrLFPToolDenied
	}
	profile, e := s.authority.IssueScope(issue)
	if e != nil {
		return e
	}
	a := domain.PMAdmission{SubjectID: actor, ProjectID: profile.ProjectID, IssueID: issue, ConnectionID: connection}
	if !s.allowed(a) {
		return ErrLFPToolDenied
	}
	for _, cap := range []string{"task.execute", "history.read"} {
		if _, e = s.authority.Authorize(actor, a.ProjectID, issue, issue, cap, 0); e != nil {
			return e
		}
	}
	if _, e = s.provider(a); e != nil {
		return e
	}
	if e = s.checkBatch(a); e != nil {
		return e
	}
	s.mu.Lock()
	free := s.hasStartSlot(issue, true)
	s.mu.Unlock()
	if !free {
		return errors.New("EXECUTION_CAPACITY_OR_RECOVERY_REQUIRED")
	}
	if resume != "" {
		s.mu.Lock()
		previous := s.sessions[resume]
		ok := previous != nil && previous.record.Contained && previous.record.State == "contained" && previous.record.Admission.State == "isolated" && previous.record.ThreadID != "" && previous.record.Admission.IssueID == issue && previous.record.Admission.ConnectionID == connection
		var manifest map[string]string
		if ok {
			manifest = previous.record.Checkpoint
		}
		s.mu.Unlock()
		if !ok {
			return ErrLFPToolDenied
		}
		if err := verifyResumeCheckpoint(filepath.Join(s.config.Root, "checkpoints", resume), manifest); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// A rejected, never-dispatched admission is a known cancellation. This covers
// concurrent HTTP admission races without leaving an orphaned writer ticket.
func (s *LFPExecutionService) CancelUnstarted(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions[id] == nil {
		_ = s.authority.TransitionAdmission(id, "queued", "cancelled", "")
	}
}

// Start receives an admission created by PMRepo's transactional writer fence.
// Requests never choose a workspace, executable, provider URL or credential.
func (s *LFPExecutionService) Start(ctx context.Context, actor, id, key, text, resume string) (LFPExecutionRecord, error) {
	return s.startContext(ctx, actor, id, key, text, resume, "")
}
func (s *LFPExecutionService) startContext(ctx context.Context, actor, id, key, text, resume, contextID string) (LFPExecutionRecord, error) {
	if key == "" || len(key) > 128 || strings.TrimSpace(text) == "" || len(text) > 16000 {
		return LFPExecutionRecord{}, ErrLFPToolDenied
	}
	a, e := s.authority.ExecutionAccess(ctx, actor, id, "task.execute")
	if e != nil || a.SubjectID != actor {
		return LFPExecutionRecord{}, ErrLFPToolDenied
	}
	if e = s.authorize(ctx, a); e != nil {
		return LFPExecutionRecord{}, e
	}
	if _, e = s.provider(a); e != nil {
		return LFPExecutionRecord{}, e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return LFPExecutionRecord{}, ErrLFPToolDenied
	}
	if old := s.sessions[id]; old != nil {
		if len(old.record.Turns) > 0 && old.record.Turns[0].Key == key && old.record.Turns[0].PromptHash == toolHash([]byte(text)) && old.record.ResumeFrom == resume && old.record.Turns[0].ContextID == contextID {
			return cloneLFPExecution(old.record), nil
		}
		return LFPExecutionRecord{}, ErrLFPUnknown
	}
	if !s.hasStartSlot(a.IssueID, false) {
		return LFPExecutionRecord{}, errors.New("EXECUTION_CAPACITY_OR_RECOVERY_REQUIRED")
	}
	for _, previous := range s.sessions {
		r := previous.record
		if r.Admission.IssueID == a.IssueID && r.ThreadID != "" {
			if r.Admission.ConnectionID != a.ConnectionID || resume == "" {
				return LFPExecutionRecord{}, ErrLFPToolDenied
			}
			source := s.sessions[resume]
			if source == nil || r.Admission.Generation > source.record.Admission.Generation {
				return LFPExecutionRecord{}, ErrLFPToolDenied
			}
		}
	}
	if a.State != "queued" {
		return LFPExecutionRecord{}, ErrLFPUnknown
	}
	l := &lfpExecutionLive{record: LFPExecutionRecord{Admission: a, State: "starting", ResumeFrom: resume, Turns: []LFPExecutionTurn{{Key: key, PromptHash: toolHash([]byte(text)), ContextID: contextID, State: "queued"}}}, busy: true, done: make(chan struct{})}
	if resume != "" {
		old := s.sessions[resume]
		if old == nil || !old.record.Contained || old.record.State != "contained" || old.record.Admission.State != "isolated" || old.record.ThreadID == "" || old.record.Admission.IssueID != a.IssueID || old.record.Admission.ConnectionID != a.ConnectionID || len(old.record.Checkpoint) == 0 {
			return LFPExecutionRecord{}, ErrLFPToolDenied
		}
		if _, e = s.authority.ExecutionAccess(ctx, actor, resume, "history.read"); e != nil {
			return LFPExecutionRecord{}, e
		}
		l.record.ThreadID = old.record.ThreadID
	}
	s.sessions[id] = l
	if e = s.save(l); e != nil {
		delete(s.sessions, id)
		return LFPExecutionRecord{}, e
	}
	runctx, cancel := context.WithCancel(context.Background())
	l.cancel = cancel
	l.ctx = runctx
	go s.launch(runctx, l, text)
	return cloneLFPExecution(l.record), nil
}
func cloneLFPExecution(r LFPExecutionRecord) LFPExecutionRecord {
	b, _ := json.Marshal(r)
	var c LFPExecutionRecord
	_ = json.Unmarshal(b, &c)
	return c
}
func (s *LFPExecutionService) fail(l *lfpExecutionLive) {
	s.failCode(l, "EXECUTION_RESULT_UNKNOWN")
}
func (s *LFPExecutionService) failCode(l *lfpExecutionLive, code string) {
	s.mu.Lock()
	s.failLocked(l, code)
	s.mu.Unlock()
}
func (s *LFPExecutionService) failLocked(l *lfpExecutionLive, code string) {
	l.record.Unknown = true
	l.record.Contained = false
	if l.record.FailureCode == "" || code != "EXECUTION_RESULT_UNKNOWN" {
		l.record.FailureCode = code
	}
	l.record.State = "unknown"
	for i := range l.record.Turns {
		if l.record.Turns[i].State == "inflight" || l.record.Turns[i].State == "queued" {
			l.record.Turns[i].State = "unknown"
		}
	}
	_ = s.save(l)
}
func (s *LFPExecutionService) launch(ctx context.Context, l *lfpExecutionLive, text string) {
	defer close(l.done)
	if e := s.initialize(ctx, l); e != nil {
		if errors.Is(e, ErrLFPCheckpointUnavailable) {
			s.failCode(l, ErrLFPCheckpointUnavailable.Error())
		} else {
			s.fail(l)
		}
		_ = s.contain(l)
		return
	}
	watchDone := make(chan struct{})
	admission := l.record.Admission
	go func() {
		defer close(watchDone)
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if s.authorize(ctx, admission) != nil {
					l.cancel()
					return
				}
			}
		}
	}()
	s.mu.Lock()
	turnDone := make(chan struct{})
	l.turnDone = turnDone
	s.mu.Unlock()
	go s.executeTurn(l, text, turnDone)
	// One owner retains the model and writer between turns. Stop/revoke/expiry
	// cancels this owner. turn/start calls run separately while it waits here.
	select {
	case <-ctx.Done():
	case <-l.model.done:
		if ctx.Err() == nil {
			s.fail(l)
		}
		l.cancel()
	}
	s.mu.Lock()
	tc := l.turnCancel
	s.mu.Unlock()
	if tc != nil {
		tc()
	}
	// Process containment precedes joining turn bookkeeping. A failed journal
	// write or stuck worker must never keep the model/tool lifelines open.
	_ = s.contain(l)
	<-watchDone
}

func (s *LFPExecutionService) executeTurn(l *lfpExecutionLive, text string, done chan struct{}) {

	err := s.runTurn(l.ctx, l, text)
	s.mu.Lock()
	round := l.record.Turns[len(l.record.Turns)-1].BatchRoundID
	s.mu.Unlock()
	if err != nil && s.batch != nil && round != "" {
		_ = s.batch.FinishRound(round, "unknown")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Close the captured channel under the same lock that publishes ready. A
	// following turn cannot replace the channel before its predecessor closes it.
	defer close(done)
	l.turnCancel = nil
	if err != nil {
		s.failLocked(l, "EXECUTION_RESULT_UNKNOWN")
		l.cancel()
		return
	}
	if l.ctx.Err() != nil {
		return
	}
	l.busy = false
	l.record.State = "ready"
	if err = s.save(l); err != nil {
		s.failLocked(l, "EXECUTION_JOURNAL_FAILED")
		l.cancel()
	}
}
func (s *LFPExecutionService) initialize(ctx context.Context, l *lfpExecutionLive) error {
	a := l.record.Admission
	if e := s.authorize(ctx, a); e != nil {
		return e
	}
	home := filepath.Join(s.config.Root, "native", a.ID)
	if e := os.MkdirAll(home, 0777); e != nil {
		return e
	}
	if e := os.Chmod(home, 0777); e != nil {
		return e
	}
	tools, e := s.newTools()
	if e != nil {
		return e
	}
	l.tools = tools
	workspace, _ := tools.Workspace(a.ID)
	if e = os.MkdirAll(workspace, 0777); e != nil {
		return e
	}
	if l.record.ResumeFrom != "" {
		s.mu.Lock()
		previous := cloneLFPExecution(s.sessions[l.record.ResumeFrom].record)
		s.mu.Unlock()
		checkpoint := filepath.Join(s.config.Root, "checkpoints", previous.Admission.ID)
		if e := verifyResumeCheckpoint(checkpoint, previous.Checkpoint); e != nil {
			return e
		}
		if e = lfpCopyTree(filepath.Join(checkpoint, "workspace"), workspace); e != nil {
			return e
		}
		if e = lfpCopyTree(filepath.Join(checkpoint, "native"), home); e != nil {
			return e
		}
	}

	if l.record.ResumeFrom == "" {
		if seed, ok := s.config.WorkspaceSeeds[a.IssueID]; ok {
			real, e := filepath.EvalSymlinks(seed.Directory)
			if e != nil || !filepath.IsAbs(seed.Directory) || real != seed.Directory {
				return ErrLFPToolDenied
			}
			hashes, e := lfpTreeHash(seed.Directory)
			if e != nil || len(seed.Digest) != 64 || toolHash(mustLFPJSON(hashes)) != seed.Digest {
				return ErrLFPUnknown
			}
			if e = lfpCopyTree(seed.Directory, workspace); e != nil {
				return e
			}
			s.mu.Lock()
			l.record.SeedDigest = seed.Digest
			e = s.save(l)
			s.mu.Unlock()
			if e != nil {
				return e
			}
		}
	}
	obj, e := s.transport.Intent(a.ID, home)
	if e != nil {
		return e
	}
	s.mu.Lock()
	l.record.Model = obj
	e = s.save(l)
	s.mu.Unlock()
	if e != nil {
		return e
	}
	if e = s.authority.TransitionAdmission(a.ID, "queued", "prepared", ""); e != nil {
		return e
	}
	if e = s.transport.create(ctx, &obj); e != nil {
		return e
	}
	s.mu.Lock()
	l.record.Model = obj
	e = s.save(l)
	s.mu.Unlock()
	if e != nil {
		return e
	}
	if e = s.authority.TransitionAdmission(a.ID, "prepared", "running", ""); e != nil {
		return e
	}
	a, e = s.authority.AdmissionRecord(a.ID)
	if e != nil {
		return e
	}
	s.mu.Lock()
	l.record.Admission = a
	e = s.save(l)
	s.mu.Unlock()
	if e != nil {
		return e
	}
	live, e := s.transport.start(ctx, obj, func(c context.Context, body []byte) (LFPProviderReply, error) { return s.forward(c, l, body) })
	if e != nil {
		return e
	}
	l.model = live
	if _, e = live.rpc(ctx, "initialize", map[string]any{"clientInfo": map[string]string{"name": "meldloop-pm", "version": "1.0"}, "capabilities": map[string]bool{"experimentalApi": true}}); e != nil {
		return e
	}
	if e = live.write(map[string]any{"kind": "rpc", "message": map[string]any{"method": "initialized", "params": map[string]any{}}}); e != nil {
		return e
	}
	p, e := s.provider(a)
	if e != nil {
		return e
	}
	params := map[string]any{"cwd": "/workspace", "model": p.Model, "approvalPolicy": "never", "sandbox": "danger-full-access", "persistExtendedHistory": true}
	params["developerInstructions"] = "For task workspace operations, call meldloop_exec, meldloop_apply_patch, or meldloop_write_stdin directly as named functions with JSON arguments. The code-mode exec wrapper is unavailable."
	if p.ReasoningEffort != "" {
		params["config"] = map[string]any{"model_reasoning_effort": p.ReasoningEffort}
	}
	method := "thread/start"
	if l.record.ThreadID != "" {
		method = "thread/resume"
		params["threadId"] = l.record.ThreadID
	} else {
		params["dynamicTools"] = lfpDynamicTools()
	}
	result, e := live.rpc(ctx, method, params)
	if e != nil {
		return e
	}
	var response struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if json.Unmarshal(result, &response) != nil || response.Thread.ID == "" || (l.record.ThreadID != "" && response.Thread.ID != l.record.ThreadID) {
		return ErrLFPUnknown
	}
	s.mu.Lock()
	l.record.ThreadID = response.Thread.ID
	e = s.save(l)
	s.mu.Unlock()
	return e
}

// Some native models advertise tools inside Responses input, including a code-mode
// host which is disabled in the model container. Keep the thread history, but
// describe only the registered controller functions to the provider.
func lfpDirectToolRequest(body []byte, payload map[string]json.RawMessage) ([]byte, error) {
	input := bytes.TrimSpace(payload["input"])
	if len(input) == 0 || input[0] != '[' {
		return body, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(input, &items); err != nil {
		return nil, ErrLFPToolDenied
	}
	kept := items[:0]
	hasManifest := false
	for _, item := range items {
		var header struct{ Type, Role string }
		if err := json.Unmarshal(item, &header); err != nil {
			return nil, ErrLFPToolDenied
		}
		if header.Type == "additional_tools" {
			if header.Role != "developer" {
				return nil, ErrLFPToolDenied
			}
			hasManifest = true
			continue
		}
		kept = append(kept, item)
	}
	if !hasManifest {
		return body, nil
	}
	// Preserve any separately declared, already validated UI function. The
	// schemas for workspace tools always come from our runtime registration.
	var explicit []json.RawMessage
	if raw := payload["tools"]; raw != nil {
		if err := json.Unmarshal(raw, &explicit); err != nil {
			return nil, ErrLFPToolDenied
		}
	}
	var functions []any
	for _, raw := range explicit {
		var tool struct{ Name string }
		if err := json.Unmarshal(raw, &tool); err != nil {
			return nil, ErrLFPToolDenied
		}
		if tool.Name == "request_user_input" {
			functions = append(functions, raw)
		}
	}
	for _, tool := range lfpDynamicTools() {
		functions = append(functions, map[string]any{
			"type": "function", "name": tool["name"],
			"description": tool["description"], "parameters": tool["inputSchema"], "strict": false,
		})
	}
	var err error
	payload["tools"], err = json.Marshal(functions)
	if err != nil {
		return nil, err
	}
	payload["input"], err = json.Marshal(kept)
	if err != nil {
		return nil, err
	}
	return json.Marshal(payload)
}

func (s *LFPExecutionService) forward(ctx context.Context, l *lfpExecutionLive, body []byte) (LFPProviderReply, error) {
	s.mu.Lock()
	a := l.record.Admission
	s.mu.Unlock()
	if e := s.authorize(ctx, a); e != nil {
		return LFPProviderReply{}, e
	}
	p, e := s.provider(a)
	if e != nil {
		return LFPProviderReply{}, e
	}
	var payload map[string]json.RawMessage
	if json.Unmarshal(body, &payload) != nil {
		return LFPProviderReply{}, ErrLFPToolDenied
	}
	var model string
	_ = json.Unmarshal(payload["model"], &model)
	if model != p.Model {
		return LFPProviderReply{}, ErrLFPToolDenied
	}
	var providerTools []struct{ Type, Name string }
	// Native clients may encode their tool guide in the model input and omit
	// this optional field. An explicit field must still be an allowlisted array;
	// runtime dispatch independently rejects every unregistered tool request.
	if raw, ok := payload["tools"]; ok {
		if len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '[' || json.Unmarshal(raw, &providerTools) != nil {
			return LFPProviderReply{}, ErrLFPToolDenied
		}
	}
	for _, tool := range providerTools {
		if tool.Type != "function" || !containsToolString([]string{"request_user_input", "meldloop_exec", "meldloop_apply_patch", "meldloop_write_stdin"}, tool.Name) {
			return LFPProviderReply{}, ErrLFPToolDenied
		}
	}
	var background bool
	if raw, ok := payload["background"]; ok && (json.Unmarshal(raw, &background) != nil || background) {
		return LFPProviderReply{}, ErrLFPToolDenied
	}
	body, e = lfpDirectToolRequest(body, payload)
	if e != nil {
		return LFPProviderReply{}, e
	}
	headers, e := lfpProviderHeaders(p)
	if e != nil {
		return LFPProviderReply{}, e
	}
	transport, e := lfpProviderTransport(p)
	if e != nil {
		return LFPProviderReply{}, e
	}
	s.mu.Lock()
	idx := len(l.record.Turns) - 1
	if idx < 0 {
		s.mu.Unlock()
		return LFPProviderReply{}, ErrLFPToolDenied
	}
	turn := &l.record.Turns[idx]
	if turn.State != "inflight" || turn.ProviderRequests >= p.MaxRequests || !time.Now().Before(turn.DeadlineAt) {
		s.mu.Unlock()
		return LFPProviderReply{}, ErrLFPToolDenied
	}
	deadline := turn.DeadlineAt
	round := turn.BatchRoundID
	requestID := ""
	if s.batch != nil {
		requestID, e = s.batch.ReserveRequest(round)
		if e != nil {
			s.mu.Unlock()
			return LFPProviderReply{}, e
		}
	} else if p.AllowExternal {
		s.mu.Unlock()
		return LFPProviderReply{}, ErrLFPBudget
	}
	turn.ProviderRequests++
	receipt := len(turn.ProviderReceipts)
	localReceiptID := requestID
	if localReceiptID == "" {
		localReceiptID = a.ID + ":" + turn.Key + ":" + strconv.Itoa(receipt)
	}
	turn.ProviderReceipts = append(turn.ProviderReceipts, LFPProviderReceipt{State: "intent", BatchRequestID: requestID})
	e = s.save(l)
	s.mu.Unlock()
	if e != nil {
		return LFPProviderReply{}, e
	}
	requestctx, cancelDeadline := context.WithDeadline(ctx, deadline)
	defer cancelDeadline()
	requestctx, cancel := context.WithTimeout(requestctx, 85*time.Second)
	defer cancel()
	req, e := http.NewRequestWithContext(requestctx, "POST", p.URL, bytes.NewReader(body))
	if e != nil {
		return LFPProviderReply{}, e
	}
	req.Header = headers
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	// Every failure after precharge remains spent, including pre-send revocation.
	finish := func(result lfpResponse) error {
		status := result.Evidence.Status
		known := result.Evidence.Outcome != "unknown" && result.Evidence.Sent
		evidenceErr := lfpSaveResponseEvidence(s.config.Root, localReceiptID, result.Evidence)
		if evidenceErr != nil {
			known = false
		}
		hash := ""
		var usage json.RawMessage
		state := "unknown"
		if known {
			state = "completed"
			hash = result.Evidence.SHA256
			usage = result.Usage
		}
		var ledgerError error
		if s.batch != nil {
			ledgerStatus := 0
			if known {
				ledgerStatus = status
			}
			ledgerError = s.batch.RecordRequest(round, requestID, result.Evidence.Sent, ledgerStatus, hash, usage)
		}
		s.mu.Lock()
		diagnostic := result.diagnostic()
		l.record.Turns[idx].ProviderReceipts[receipt] = LFPProviderReceipt{State: state, Status: status, ResponseHash: hash, Usage: usage, BatchRequestID: requestID, SentConfirmed: result.Evidence.Sent, Diagnostic: &diagnostic}
		saveError := s.save(l)
		s.mu.Unlock()
		if ledgerError != nil {
			return ledgerError
		}
		if saveError != nil {
			return saveError
		}
		if !known {
			return ErrLFPUnknown
		}
		return nil
	}
	if e = s.authorize(requestctx, a); e != nil {
		_ = finish(lfpEmptyResponse())
		return LFPProviderReply{}, e
	}
	result := lfpDoResponse(client, req)
	if fe := finish(result); fe != nil {
		return LFPProviderReply{}, fe
	}
	if e = s.authorize(ctx, a); e != nil {
		return LFPProviderReply{}, e
	}
	return LFPProviderReply{Status: result.Evidence.Status, ContentType: result.ContentType, Body: result.Data}, nil
}

func lfpProviderUsage(data []byte) json.RawMessage {
	var usage json.RawMessage
	stream := !json.Valid(data)
	for _, line := range lfpProviderPayloads(data, stream) {
		var v struct {
			Response struct {
				Usage json.RawMessage `json:"usage"`
			} `json:"response"`
			Usage json.RawMessage `json:"usage"`
		}
		if lfpUniqueJSONObject(line) && lfpProtocolKeys(line, "response") && json.Unmarshal(line, &v) == nil {
			// response.created commonly carries usage:null. Keep the last actual
			// usage object so it cannot hide the terminal response's accounting.
			if len(v.Response.Usage) > 0 && string(bytes.TrimSpace(v.Response.Usage)) != "null" {
				usage = v.Response.Usage
			}
			if len(v.Usage) > 0 && string(bytes.TrimSpace(v.Usage)) != "null" {
				usage = v.Usage
			}
		}
	}
	return lfpSafeProviderUsage(usage)
}
func (s *LFPExecutionService) runTurn(parent context.Context, l *lfpExecutionLive, text string) error {
	ctx, cancel := context.WithTimeout(parent, time.Duration(s.config.TurnTimeoutSeconds)*time.Second)
	defer cancel()
	if e := s.authorize(ctx, l.record.Admission); e != nil {
		return e
	}
	s.mu.Lock()
	l.turnCancel = cancel
	idx := len(l.record.Turns) - 1
	if err := s.readContextLineage(l.record.Admission.SubjectID, l.record); err != nil {
		s.mu.Unlock()
		return err
	}
	plan, err := s.resolveContext(l.record.Admission.SubjectID, l.record.Admission.IssueID, l.record.Turns[idx].ContextID)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	input, err := turnInput(plan, text)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	l.record.Turns[idx].State = "inflight"
	l.record.Turns[idx].DeadlineAt, _ = ctx.Deadline()
	if s.batch != nil {
		a := l.record.Admission
		conn, err := s.authority.ResolveConnection(a.SubjectID, a.ConnectionID, "execution", a.ProjectID)
		if err != nil {
			s.mu.Unlock()
			return err
		}
		p, err := s.provider(a)
		if err != nil {
			s.mu.Unlock()
			return err
		}
		scope := LFPBatchScope{ProjectID: a.ProjectID, IssueID: a.IssueID, SubjectID: a.SubjectID, ConnectionID: a.ConnectionID, CredentialRef: conn.CredentialRef, Model: p.Model, AccountHash: p.AccountHash}
		round, err := s.batch.ReserveRound(s.config.Batch.Participant, a.ID+":"+l.record.Turns[idx].Key, scope, l.record.Turns[idx].DeadlineAt)
		if err != nil {
			s.mu.Unlock()
			return err
		}
		l.record.Turns[idx].BatchRoundID = round
	}

	l.record.State = "running"
	e := s.save(l)
	s.mu.Unlock()
	if e != nil {
		return e
	}
	result, e := l.model.rpc(ctx, "turn/start", map[string]any{"threadId": l.record.ThreadID, "input": []map[string]string{{"type": "text", "text": input}}})
	if e != nil {
		return e
	}
	var start struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if json.Unmarshal(result, &start) != nil || start.Turn.ID == "" {
		return ErrLFPUnknown
	}
	s.mu.Lock()
	l.record.Turns[idx].ID = start.Turn.ID
	if plan.ID != "" {
		l.record.Turns[idx].LoadedHash = plan.InputHash
		l.record.Turns[idx].SentInputHash = toolHash([]byte(input))
	}
	e = s.save(l)
	s.mu.Unlock()
	if e != nil {
		return e
	}
	binding := LFPToolBinding{Admission: l.record.Admission, ThreadID: l.record.ThreadID, TurnID: start.Turn.ID}
	router, e := NewLFPToolRouter(filepath.Join(s.config.Root, "router"), binding, s.authority, l.tools, 30*time.Second)
	if e != nil {
		return e
	}
	if s.batch != nil {
		router.enforceRegisteredTimeouts = true
		router.longTestCommands = append([]string(nil), s.config.LongTestCommands...)
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case m, ok := <-l.model.messages:
			if !ok {
				return ErrLFPUnknown
			}
			if len(m.ID) > 0 && m.Method != "" {
				if m.Method != "item/tool/call" {
					if e = l.model.reject(m.ID); e != nil {
						return e
					}
					continue
				}
				tool, e := router.DispatchAppServer(ctx, m.Method, m.Params)
				if e != nil {
					_ = l.model.reject(m.ID)
					return e
				}
				raw, _ := json.Marshal(tool)
				if e = l.model.write(map[string]any{"kind": "rpc", "message": map[string]any{"id": m.ID, "result": map[string]any{"contentItems": []map[string]string{{"type": "inputText", "text": string(raw)}}, "success": true}}}); e != nil {
					return e
				}
			}
			if m.Method == "item/completed" {
				var v struct {
					ThreadID string                      `json:"threadId"`
					TurnID   string                      `json:"turnId"`
					Item     struct{ Type, Text string } `json:"item"`
				}
				if json.Unmarshal(m.Params, &v) != nil {
					return ErrLFPUnknown
				}
				if v.Item.Type == "commandExecution" || v.Item.Type == "fileChange" {
					return ErrLFPToolDenied
				}
				if v.Item.Type == "agentMessage" {
					if v.ThreadID != binding.ThreadID || v.TurnID != binding.TurnID || len(v.Item.Text) > 1<<20 {
						return ErrLFPUnknown
					}
					s.mu.Lock()
					l.record.Turns[idx].Output = v.Item.Text
					e = s.save(l)
					s.mu.Unlock()
					if e != nil {
						return e
					}
				}
			}
			if m.Method == "turn/completed" {
				var v struct {
					ThreadID string                      `json:"threadId"`
					Turn     struct{ ID, Status string } `json:"turn"`
				}
				if json.Unmarshal(m.Params, &v) != nil || v.ThreadID != binding.ThreadID || v.Turn.ID != binding.TurnID || v.Turn.Status != "completed" {
					return ErrLFPUnknown
				}
				if e = s.authorize(ctx, binding.Admission); e != nil {
					return e
				}

				if s.batch != nil {
					if e = s.batch.FinishRound(l.record.Turns[idx].BatchRoundID, "completed"); e != nil {
						return e
					}
				}
				s.mu.Lock()
				l.record.Turns[idx].State = "completed"
				l.turnCancel = nil
				e = s.save(l)
				s.mu.Unlock()
				return e
			}
		}
	}
}
func (s *LFPExecutionService) Turn(ctx context.Context, actor, id, key, text string) (LFPExecutionRecord, error) {
	return s.turnContext(ctx, actor, id, key, text, "")
}
func (s *LFPExecutionService) turnContext(ctx context.Context, actor, id, key, text, contextID string) (LFPExecutionRecord, error) {
	if key == "" || len(key) > 128 || strings.TrimSpace(text) == "" || len(text) > 16000 {
		return LFPExecutionRecord{}, ErrLFPToolDenied
	}
	a, e := s.authority.ExecutionAccess(ctx, actor, id, "task.execute")
	if e != nil || a.SubjectID != actor {
		return LFPExecutionRecord{}, ErrLFPToolDenied
	}
	if e = s.authorize(ctx, a); e != nil {
		return LFPExecutionRecord{}, e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.sessions[id]
	if l == nil {
		return LFPExecutionRecord{}, ErrLFPToolDenied
	}
	for _, turn := range l.record.Turns {
		if turn.Key == key {
			if turn.PromptHash != toolHash([]byte(text)) || turn.ContextID != contextID {
				return LFPExecutionRecord{}, ErrLFPUnknown
			}
			return cloneLFPExecution(l.record), nil
		}
	}
	if e = s.checkBatch(a); e != nil {
		return LFPExecutionRecord{}, e
	}
	if l.busy || l.record.State != "ready" || l.record.Unknown || l.record.Contained || s.closed || l.ctx == nil || l.ctx.Err() != nil {
		return LFPExecutionRecord{}, ErrLFPUnknown
	}
	// Stage a new turn without changing the live worker/channel. A failed save
	// has not dispatched anything, but persistence may be ambiguous after rename;
	// freeze and contain the existing session instead of allowing another turn.
	staged := &lfpExecutionLive{record: cloneLFPExecution(l.record)}
	staged.record.Turns = append(staged.record.Turns, LFPExecutionTurn{Key: key, PromptHash: toolHash([]byte(text)), ContextID: contextID, State: "queued"})
	staged.record.State = "starting_turn"
	if e = s.save(staged); e != nil {
		s.failLocked(l, "EXECUTION_JOURNAL_FAILED")
		l.cancel()
		return LFPExecutionRecord{}, e
	}
	l.record = staged.record
	l.busy = true
	turnDone := make(chan struct{})
	l.turnDone = turnDone
	go s.executeTurn(l, text, turnDone)
	return cloneLFPExecution(l.record), nil
}
func (s *LFPExecutionService) Read(ctx context.Context, actor, id string) (LFPExecutionRecord, error) {
	if _, e := s.authority.ExecutionAccess(ctx, actor, id, "history.read"); e != nil {
		return LFPExecutionRecord{}, e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.sessions[id]
	if l == nil {
		return LFPExecutionRecord{}, ErrLFPToolDenied
	}
	if err := s.readContextLineage(actor, l.record); err != nil {
		return LFPExecutionRecord{}, err
	}
	return cloneLFPExecution(l.record), nil
}
func (s *LFPExecutionService) Stop(ctx context.Context, actor, id string) error {
	if e := s.authority.RequestExecutionStop(ctx, actor, id); e != nil {
		return e
	}
	s.mu.Lock()
	l := s.sessions[id]
	if l == nil {
		s.mu.Unlock()
		return ErrLFPUnknown
	}
	if l.cancel != nil {
		l.cancel()
	}
	done := l.done
	s.mu.Unlock()
	if done == nil {
		return s.contain(l)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		s.mu.Lock()
		ok := l.record.Contained && l.record.Admission.State == "isolated"
		s.mu.Unlock()
		if !ok {
			// Reconcile a failed checkpoint/journal after storage is restored. This
			// only inspects/stops the original objects; it never resends a turn.
			return s.contain(l)
		}
		return nil
	}
}

func (s *LFPExecutionService) contain(l *lfpExecutionLive) error {
	l.containMu.Lock()
	defer l.containMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s.mu.Lock()
	r := cloneLFPExecution(l.record)
	turnDone := l.turnDone
	l.record.State = "stopping"
	_ = s.save(l)
	s.mu.Unlock()
	tools := l.tools
	if tools == nil {
		tools, _ = s.newTools()
	}
	// Neither side waits for the other's Docker queries or journal writes before
	// closing its lifeline. Both independently verify their exact owned object.
	modelResult := make(chan error, 1)
	go func() {
		if r.Model.Name == "" { // No intent means no model dispatch occurred.
			modelResult <- nil
			return
		}
		modelResult <- s.transport.Contain(ctx, &r.Model, l.model)
	}()
	toolOK := tools != nil && tools.Isolate(ctx, LFPToolBinding{Admission: r.Admission}) == nil
	modelOK := <-modelResult == nil
	if !modelOK {
		s.failCode(l, "EXECUTION_MODEL_CONTAINMENT_UNCONFIRMED")
		return ErrLFPUnknown
	}
	if !toolOK {
		s.failCode(l, "EXECUTION_TOOL_CONTAINMENT_UNCONFIRMED")
		return ErrLFPUnknown
	}
	if turnDone != nil {
		select {
		case <-turnDone:
		case <-ctx.Done():
			s.failCode(l, "EXECUTION_TURN_UNSETTLED")
			return ErrLFPUnknown
		}
	}
	ws, _ := tools.Workspace(r.Admission.ID)
	if e := os.MkdirAll(ws, 0777); e != nil {
		s.fail(l)
		return e
	}
	checkpoint := filepath.Join(s.config.Root, "checkpoints", r.Admission.ID)
	if e := os.MkdirAll(checkpoint, 0700); e != nil {
		s.fail(l)
		return e
	}
	if e := lfpCopyTree(ws, filepath.Join(checkpoint, "workspace")); e != nil {
		s.fail(l)
		return e
	}
	if r.Model.Home != "" {
		if e := lfpCopyTree(r.Model.Home, filepath.Join(checkpoint, "native")); e != nil {
			s.fail(l)
			return e
		}
	}
	hashes, e := lfpTreeHash(checkpoint)
	if e != nil {
		s.fail(l)
		return e
	}
	s.mu.Lock()
	l.record.Model = r.Model
	l.record.Checkpoint = hashes
	l.record.State = "checkpointed"
	l.record.Contained = true
	for i := range l.record.Turns {
		if l.record.Turns[i].State != "completed" {
			l.record.Turns[i].State = "unknown"
			l.record.Unknown = true
		}
	}
	e = s.save(l)
	s.mu.Unlock()
	if e != nil {
		s.fail(l)
		return e
	}
	// Durable containment and a verified checkpoint precede writer release.
	a, e := s.authority.AdmissionRecord(r.Admission.ID)
	if e != nil {
		return e
	}
	if a.State != "terminated" && a.State != "isolated" && a.State != "cancelled" {
		if a.State == "queued" {
			if e = s.authority.TransitionAdmission(a.ID, "queued", "unknown", ""); e != nil {
				return e
			}
			a.State = "unknown"
		}
		if e = s.authority.TransitionAdmission(a.ID, a.State, "isolated", toolHash(mustLFPJSON(hashes))); e != nil {
			return e
		}
	}
	s.mu.Lock()
	l.record.Admission.State = "isolated"
	l.record.State = "contained"
	e = s.save(l)
	s.mu.Unlock()
	if e != nil {
		s.failCode(l, "EXECUTION_JOURNAL_FAILED")
	}

	if e == nil && s.batch != nil {
		s.mu.Lock()
		turns := append([]LFPExecutionTurn(nil), l.record.Turns...)
		s.mu.Unlock()
		for _, turn := range turns {
			if turn.BatchRoundID != "" && turn.State != "completed" {
				if be := s.batch.FinishRound(turn.BatchRoundID, "contained"); be != nil {
					// Provider accounting may stay unknown after local containment succeeds.
					// Keep the member readback service available; the ledger still forbids
					// every subsequent reservation, and the queue remains blocked.
					s.mu.Lock()
					l.record.Unknown = true
					l.record.FailureCode = "BATCH_PROVIDER_RESULT_UNKNOWN"
					se := s.save(l)
					s.mu.Unlock()
					if se != nil {
						return se
					}
				}
			}
		}
	}
	return e
}
func mustLFPJSON(v any) []byte { b, _ := json.Marshal(v); return b }

// Recover contains both model and tool objects. It never restarts a process or
// retries a turn. A settled checkpoint can also recover after all its containers are gone.
func (s *LFPExecutionService) Recover() error {
	admissions, e := s.authority.ExecutionAdmissions(s.config.AllowedProjects)
	if e != nil {
		return e
	}
	for _, a := range admissions {
		if s.sessions[a.ID] != nil {
			continue
		}
		if a.State != "queued" {
			return ErrLFPUnknown
		}
		// Transition to prepared happens only after a model intent is fsynced.
		// A queued ticket with no journal therefore has never dispatched.
		if e = s.authority.TransitionAdmission(a.ID, "queued", "cancelled", ""); e != nil {
			return e
		}
	}
	for _, l := range s.sessions {
		if l.record.Contained && l.record.Admission.State == "isolated" {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			obj := l.record.Model
			var containmentErr error
			if obj.Name != "" {
				containmentErr = s.transport.Contain(ctx, &obj, nil)
			}
			tools, err := s.newTools()
			if err != nil {
				cancel()
				return err
			}
			if containmentErr == nil {
				containmentErr = tools.Isolate(ctx, LFPToolBinding{Admission: l.record.Admission})
			}
			if containmentErr != nil && !s.settledObjectsAbsent(ctx, l.record, tools) {
				cancel()
				return ErrLFPUnknown
			}
			cancel()
			hashes, e := lfpTreeHash(filepath.Join(s.config.Root, "checkpoints", l.record.Admission.ID))
			if e != nil || !equalLFPHashes(hashes, l.record.Checkpoint) {
				return ErrLFPUnknown
			}
			continue
		}
		s.fail(l)
		if e := s.contain(l); e != nil {
			return e
		}
	}
	return nil
}
func (s *LFPExecutionService) Close(ctx context.Context) error {
	if s.queue != nil {
		s.queue.mu.Lock()
		cancel, done := s.queue.cancel, s.queue.done
		s.queue.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if done != nil {
			select {
			case <-done:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}

	s.mu.Lock()
	s.closed = true
	var done []chan struct{}
	for _, l := range s.sessions {
		if l.cancel != nil {
			l.cancel()
		}
		if l.done != nil {
			done = append(done, l.done)
		}
	}
	s.mu.Unlock()
	for _, d := range done {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-d:
		}
	}
	s.releaseLock()
	return nil
}

func lfpTreeHash(root string) (map[string]string, error) {
	result := map[string]string{}
	var total int64
	e := filepath.WalkDir(root, func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		if d.Type()&os.ModeSymlink != 0 {
			target, e := os.Readlink(path)
			if e != nil {
				return e
			}
			result[rel] = "symlink:" + target
			return nil
		}
		if !d.Type().IsRegular() {
			return errors.New("CHECKPOINT_SPECIAL_FILE")
		}
		fi, e := d.Info()
		if e != nil {
			return e
		}
		total += fi.Size()
		if fi.Size() > 64<<20 || total > 256<<20 {
			return errors.New("CHECKPOINT_CAPACITY")
		}
		b, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		result[rel] = fmt.Sprintf("%04o:%s", fi.Mode().Perm(), toolHash(b))
		return nil
	})
	return result, e
}
func equalLFPHashes(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
func lfpCopyTree(src, dst string) error {
	if _, e := lfpTreeHash(src); e != nil {
		return e
	}
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			if info, err := os.Lstat(target); err == nil && !info.IsDir() {
				return ErrLFPUnknown
			}
			return os.MkdirAll(target, 0777)
		}
		if d.Type()&os.ModeSymlink != 0 {
			link, e := os.Readlink(path)
			if e != nil {
				return e
			}
			if old, e := os.Readlink(target); e == nil && old == link {
				return nil
			}
			return os.Symlink(link, target)
		}
		if !d.Type().IsRegular() {
			return ErrLFPUnknown
		}
		if fi, e := os.Lstat(target); e == nil && !fi.Mode().IsRegular() {
			return ErrLFPUnknown
		}
		b, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		info, e := d.Info()
		if e != nil {
			return e
		}
		f, e := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
		if e != nil {
			return e
		}
		_, e = f.Write(b)
		if e == nil {
			e = f.Chmod(info.Mode().Perm())
		}
		if e == nil {
			e = f.Sync()
		}
		ce := f.Close()
		if e != nil {
			return e
		}
		return ce
	})
}

func LFPWorkspaceDigest(directory string) (string, error) {
	real, e := filepath.EvalSymlinks(directory)
	if e != nil || !filepath.IsAbs(directory) || real != directory {
		return "", ErrLFPToolDenied
	}
	hashes, e := lfpTreeHash(directory)
	if e != nil {
		return "", e
	}
	return toolHash(mustLFPJSON(hashes)), nil
}

func (s *LFPExecutionService) checkBatch(a domain.PMAdmission) error {
	if s.batch == nil {
		return nil
	}
	conn, e := s.authority.ResolveConnection(a.SubjectID, a.ConnectionID, "execution", a.ProjectID)
	if e != nil {
		return e
	}
	p, e := s.provider(a)
	if e != nil {
		return e
	}
	return s.batch.Check(s.config.Batch.Participant, LFPBatchScope{ProjectID: a.ProjectID, IssueID: a.IssueID, SubjectID: a.SubjectID, ConnectionID: a.ConnectionID, CredentialRef: conn.CredentialRef, Model: p.Model, AccountHash: p.AccountHash})
}
