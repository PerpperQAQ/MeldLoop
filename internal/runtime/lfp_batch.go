package runtime

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
)

var (
	ErrLFPBudget        = errors.New("BATCH_LIMIT_OR_SCOPE_DENIED")
	ErrLFPBudgetUnknown = errors.New("BATCH_LEDGER_OR_RESULT_UNKNOWN")
)

type LFPBatchLimit struct {
	Rounds   int `json:"rounds"`
	Requests int `json:"requests"`
}
type LFPBatchSpec struct {
	MaxActiveTasks   int                      `json:"max_active_tasks,omitempty"`
	ID               string                   `json:"id"`
	Authorization    string                   `json:"authorization"`
	Total            LFPBatchLimit            `json:"total"`
	Participants     map[string]LFPBatchLimit `json:"participants"`
	PerRoundRequests int                      `json:"per_round_requests"`
	RoundSeconds     int                      `json:"round_seconds"`
	ProjectID        string                   `json:"project_id"`
	IssueIDs         []string                 `json:"issue_ids"`
	SubjectIDs       []string                 `json:"subject_ids"`
	ConnectionID     string                   `json:"connection_id"`
	CredentialRef    string                   `json:"credential_ref"`
	Model            string                   `json:"model"`
	AccountHash      string                   `json:"account_hash,omitempty"`
}
type LFPBatchConfig struct {
	Directory   string `json:"directory"`
	ID          string `json:"id"`
	Participant string `json:"participant"`
}
type LFPBatchScope struct {
	ProjectID     string `json:"project_id"`
	IssueID       string `json:"issue_id"`
	SubjectID     string `json:"subject_id"`
	ConnectionID  string `json:"connection_id"`
	CredentialRef string `json:"credential_ref"`
	Model         string `json:"model"`
	AccountHash   string `json:"account_hash,omitempty"`
}
type LFPBatchRequest struct {
	ID                string                 `json:"id"`
	State             string                 `json:"state"`
	ReservedAt        time.Time              `json:"reserved_at"`
	SentConfirmed     bool                   `json:"sent_confirmed"`
	Status            int                    `json:"status,omitempty"`
	ResponseHash      string                 `json:"response_hash,omitempty"`
	Usage             json.RawMessage        `json:"usage,omitempty"`
	Cost              *float64               `json:"cost"` // Unknown unless a provider supplies actual cost.
	Diagnostic        *LFPProviderDiagnostic `json:"diagnostic,omitempty"`
	DiagnosticOutcome string                 `json:"diagnostic_outcome,omitempty"`
}
type LFPBatchRound struct {
	ID          string             `json:"id"`
	Participant string             `json:"participant"`
	Key         string             `json:"key"`
	Scope       LFPBatchScope      `json:"scope"`
	State       string             `json:"state"`
	ReservedAt  time.Time          `json:"reserved_at"`
	DeadlineAt  time.Time          `json:"deadline_at"`
	Requests    []LFPBatchRequest  `json:"requests"`
	Diagnostic  *LFPDiagnosticLink `json:"diagnostic,omitempty"`
}
type LFPBatchSnapshot struct {
	Spec   LFPBatchSpec    `json:"spec"`
	Rounds []LFPBatchRound `json:"rounds"`
}
type lfpBatchFrame struct {
	Sequence int              `json:"sequence"`
	Previous string           `json:"previous"`
	State    LFPBatchSnapshot `json:"state"`
}
type lfpBatchAnchor struct {
	Sequence int    `json:"sequence"`
	Digest   string `json:"digest"`
}
type LFPBatchLedger struct {
	directory string
	id        string
}

func validateLFPBatchSpec(s LFPBatchSpec) bool {
	if s.MaxActiveTasks < 0 || s.MaxActiveTasks > 2 || s.ID == "" || len(s.ID) > 128 || s.Authorization == "" || s.ProjectID == "" || len(s.IssueIDs) == 0 || len(s.SubjectIDs) == 0 || s.ConnectionID == "" || s.CredentialRef == "" || s.Model == "" || s.Total.Rounds < 1 || s.Total.Rounds > 12 || s.Total.Requests < 1 || s.Total.Requests > 96 || s.PerRoundRequests < 1 || s.PerRoundRequests > 8 || s.RoundSeconds < 1 || s.RoundSeconds > 120 {
		return false
	}
	total := LFPBatchLimit{}
	for name, l := range s.Participants {
		if (name != "executor" && name != "reviewer") || l.Rounds < 1 || l.Requests < 1 {
			return false
		}
		if name == "executor" && (l.Rounds > 10 || l.Requests > 80) || name == "reviewer" && (l.Rounds > 2 || l.Requests > 16) {
			return false
		}
		total.Rounds += l.Rounds
		total.Requests += l.Requests
	}
	return len(s.Participants) > 0 && total.Rounds <= s.Total.Rounds && total.Requests <= s.Total.Requests
}
func (s LFPBatchSpec) allows(v LFPBatchScope) bool {
	return v.ProjectID == s.ProjectID && containsToolString(s.IssueIDs, v.IssueID) && containsToolString(s.SubjectIDs, v.SubjectID) && v.ConnectionID == s.ConnectionID && v.CredentialRef == s.CredentialRef && v.Model == s.Model && v.AccountHash == s.AccountHash
}

// Init is a separate trusted operator action. Service startup never initializes
// or repairs a ledger. Even an empty existing directory cannot be reinitialized.
func InitializeLFPBatch(directory string, spec LFPBatchSpec) error {
	if !filepath.IsAbs(directory) || !validateLFPBatchSpec(spec) {
		return ErrLFPBudget
	}
	if e := os.Mkdir(directory, 0700); e != nil {
		return e
	}
	f, e := os.OpenFile(filepath.Join(directory, "lock"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if e != nil {
		return e
	}
	defer f.Close()
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); e != nil {
		return e
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	ledger := &LFPBatchLedger{directory: directory, id: spec.ID}
	return ledger.append(lfpBatchFrame{Sequence: 1, State: LFPBatchSnapshot{Spec: spec, Rounds: []LFPBatchRound{}}})
}
func OpenLFPBatch(directory, id string) (*LFPBatchLedger, error) {
	if !filepath.IsAbs(directory) || id == "" {
		return nil, ErrLFPBudget
	}
	l := &LFPBatchLedger{directory: directory, id: id}
	if _, e := l.Snapshot(); e != nil {
		return nil, e
	}
	return l, nil
}
func privateRegular(path string) error {
	fi, e := os.Lstat(path)
	if e != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0600 {
		return ErrLFPBudgetUnknown
	}
	return nil
}
func (l *LFPBatchLedger) locked(fn func(*lfpBatchFrame) (bool, error)) error {
	fi, e := os.Lstat(l.directory)
	if e != nil || !fi.IsDir() || fi.Mode().Perm() != 0700 {
		return ErrLFPBudgetUnknown
	}
	lockpath := filepath.Join(l.directory, "lock")
	if privateRegular(lockpath) != nil {
		return ErrLFPBudgetUnknown
	}
	f, e := os.OpenFile(lockpath, os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if e != nil {
		return ErrLFPBudgetUnknown
	}
	defer f.Close()
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); e != nil {
		return ErrLFPBudgetUnknown
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	frame, digest, e := l.read()
	if e != nil {
		return e
	}
	changed, e := fn(&frame)
	if e != nil {
		return e
	}
	if !changed {
		return nil
	}
	frame.Sequence++
	frame.Previous = digest
	return l.append(frame)
}
func decodeLFPBatch(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		return ErrLFPBudgetUnknown
	}
	return nil
}
func (l *LFPBatchLedger) read() (lfpBatchFrame, string, error) {
	var last lfpBatchFrame
	var anchor lfpBatchAnchor
	for _, name := range []string{"journal.jsonl", "anchor.json"} {
		if privateRegular(filepath.Join(l.directory, name)) != nil {
			return last, "", ErrLFPBudgetUnknown
		}
	}
	a, e := os.ReadFile(filepath.Join(l.directory, "anchor.json"))
	if e != nil || decodeLFPBatch(a, &anchor) != nil {
		return last, "", ErrLFPBudgetUnknown
	}
	f, e := os.OpenFile(filepath.Join(l.directory, "journal.jsonl"), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if e != nil {
		return last, "", ErrLFPBudgetUnknown
	}
	defer f.Close()
	data, e := io.ReadAll(io.LimitReader(f, 16<<20+1))
	if e != nil || len(data) == 0 || len(data) > 16<<20 || data[len(data)-1] != '\n' {
		return last, "", ErrLFPBudgetUnknown
	}
	lines := bytes.Split(data[:len(data)-1], []byte("\n"))
	previous := ""
	specHash := ""
	for i, line := range lines {
		var frame lfpBatchFrame
		if decodeLFPBatch(line, &frame) != nil || frame.Sequence != i+1 || frame.Previous != previous || frame.State.Spec.ID != l.id || !validateLFPBatchSnapshot(frame.State) {
			return last, "", ErrLFPBudgetUnknown
		}
		sh := toolHash(mustLFPJSON(frame.State.Spec))
		if i == 0 {
			specHash = sh
		} else if sh != specHash {
			return last, "", ErrLFPBudgetUnknown
		}
		if i > 0 && !lfpBatchMonotonic(last.State, frame.State) {
			return last, "", ErrLFPBudgetUnknown
		}
		previous = toolHash(line)
		last = frame
	}
	if anchor.Sequence != last.Sequence || anchor.Digest != previous {
		return last, "", ErrLFPBudgetUnknown
	}
	return last, previous, nil
}
func validateLFPBatchSnapshot(s LFPBatchSnapshot) bool {
	if !validateLFPBatchSpec(s.Spec) || len(s.Rounds) > s.Spec.Total.Rounds {
		return false
	}
	ids := map[string]bool{}
	keys := map[string]bool{}
	counts := map[string]LFPBatchLimit{}
	requests := 0
	active := map[string]bool{}
	diagnostics := 0
	for _, r := range s.Rounds {
		if r.ID == "" || ids[r.ID] || r.Key == "" || keys[r.Key] || !s.Spec.allows(r.Scope) || r.ReservedAt.IsZero() || !r.DeadlineAt.After(r.ReservedAt) || r.DeadlineAt.Sub(r.ReservedAt) > time.Duration(s.Spec.RoundSeconds)*time.Second || len(r.Requests) > s.Spec.PerRoundRequests {
			return false
		}
		ids[r.ID] = true
		keys[r.Key] = true
		limit, ok := s.Spec.Participants[r.Participant]
		if !ok {
			return false
		}
		if !containsToolString([]string{"reserved", "completed", "contained", "unknown"}, r.State) {
			return false
		}
		if r.Diagnostic != nil {
			diagnostics++
			if !validLFPDiagnosticRound(s, r) {
				return false
			}
		} else if r.State == "reserved" || r.State == "unknown" {
			if active[r.Scope.IssueID] {
				return false
			}
			active[r.Scope.IssueID] = true
		}
		count := counts[r.Participant]
		count.Rounds++
		count.Requests += len(r.Requests)
		counts[r.Participant] = count
		if count.Rounds > limit.Rounds || count.Requests > limit.Requests {
			return false
		}
		for _, q := range r.Requests {
			if r.Diagnostic == nil && (q.Diagnostic != nil || q.DiagnosticOutcome != "") {
				return false
			}
			if q.ID == "" || ids[q.ID] || q.ReservedAt.IsZero() || q.ReservedAt.After(r.DeadlineAt) || !containsToolString([]string{"reserved", "response", "unknown"}, q.State) {
				return false
			}
			ids[q.ID] = true
			requests++
			if q.State == "response" && (!q.SentConfirmed || q.Status < 100 || q.Status > 599 || len(q.ResponseHash) != 64) {
				return false
			}
			if (r.State == "completed" || r.State == "contained") && q.State != "response" {
				return false
			}
		}
	}
	return requests <= s.Spec.Total.Requests && len(active) <= max(1, s.Spec.MaxActiveTasks) && diagnostics <= 1
}
func lfpBatchMonotonic(old, next LFPBatchSnapshot) bool {
	if len(next.Rounds) < len(old.Rounds) || len(next.Rounds) > len(old.Rounds)+1 {
		return false
	}
	for i, a := range old.Rounds {
		b := next.Rounds[i]
		if string(mustLFPJSON(a.Diagnostic)) != string(mustLFPJSON(b.Diagnostic)) {
			return false
		}
		// Once a diagnostic exception exists, its original result is permanently
		// immutable. New evidence may only describe the new diagnostic request.
		if lfpDiagnosticProtects(next, a.ID) && string(mustLFPJSON(a)) != string(mustLFPJSON(b)) {
			return false
		}
		if a.ID != b.ID || a.Key != b.Key || a.Participant != b.Participant || a.Scope != b.Scope || !a.ReservedAt.Equal(b.ReservedAt) || !a.DeadlineAt.Equal(b.DeadlineAt) || len(b.Requests) < len(a.Requests) || len(b.Requests) > len(a.Requests)+1 {
			return false
		}
		if (a.State == "completed" || a.State == "contained") && a.State != b.State {
			return false
		}
		for j, x := range a.Requests {
			y := b.Requests[j]
			if x.ID != y.ID || !x.ReservedAt.Equal(y.ReservedAt) || x.SentConfirmed && !y.SentConfirmed || x.State == "response" && string(mustLFPJSON(x)) != string(mustLFPJSON(y)) {
				return false
			}
		}
	}
	return true
}
func (l *LFPBatchLedger) append(frame lfpBatchFrame) error {
	if !validateLFPBatchSnapshot(frame.State) {
		return ErrLFPBudgetUnknown
	}
	flags := os.O_WRONLY | os.O_APPEND | syscall.O_NOFOLLOW
	if frame.Sequence == 1 {
		flags |= os.O_CREATE | os.O_EXCL
	}
	f, e := os.OpenFile(filepath.Join(l.directory, "journal.jsonl"), flags, 0600)
	if e != nil {
		return ErrLFPBudgetUnknown
	}
	raw := mustLFPJSON(frame)
	_, e = f.Write(append(raw, '\n'))
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil || ce != nil {
		return ErrLFPBudgetUnknown
	}
	if e = toolSave(filepath.Join(l.directory, "anchor.json"), lfpBatchAnchor{Sequence: frame.Sequence, Digest: toolHash(raw)}); e != nil {
		return ErrLFPBudgetUnknown
	}
	return nil
}
func (l *LFPBatchLedger) Snapshot() (LFPBatchSnapshot, error) {
	var s LFPBatchSnapshot
	e := l.locked(func(f *lfpBatchFrame) (bool, error) { s = f.State; return false, nil })
	return s, e
}

// Unknown outcomes stop new spending across the shared batch. Receipts for
// requests already in flight can still be recorded against their own round.
func (r LFPBatchRound) hasUnknownOutcome() bool {
	if r.State == "unknown" {
		return true
	}
	for _, q := range r.Requests {
		if q.State == "unknown" {
			return true
		}
	}
	return false
}

func (l *LFPBatchLedger) ReserveRound(participant, key string, scope LFPBatchScope, deadline time.Time) (string, error) {
	id := ""
	e := l.locked(func(f *lfpBatchFrame) (bool, error) {
		s := &f.State
		limit, ok := s.Spec.Participants[participant]
		if !ok || !s.Spec.allows(scope) || strings.TrimSpace(key) == "" || len(key) > 256 {
			return false, ErrLFPBudget
		}
		counts := LFPBatchLimit{}
		requests := 0
		active := 0
		for _, r := range s.Rounds {
			if r.State == "reserved" {
				active++
				if active >= max(1, s.Spec.MaxActiveTasks) || r.Scope.IssueID == scope.IssueID {
					return false, ErrLFPBudgetUnknown
				}
			}
			if r.Key == key || r.hasUnknownOutcome() {
				return false, ErrLFPBudgetUnknown
			}
			requests += len(r.Requests)
			if r.Participant == participant {
				counts.Rounds++
				counts.Requests += len(r.Requests)
			}
		}
		if len(s.Rounds) >= s.Spec.Total.Rounds || requests >= s.Spec.Total.Requests || counts.Rounds >= limit.Rounds || counts.Requests >= limit.Requests {
			return false, ErrLFPBudget
		}
		now := time.Now().UTC()
		if !deadline.After(now) || deadline.Sub(now) > time.Duration(s.Spec.RoundSeconds)*time.Second {
			return false, ErrLFPBudget
		}
		id = uuid.NewString()
		s.Rounds = append(s.Rounds, LFPBatchRound{ID: id, Participant: participant, Key: key, Scope: scope, State: "reserved", ReservedAt: now, DeadlineAt: deadline, Requests: []LFPBatchRequest{}})
		return true, nil
	})
	return id, e
}
func (l *LFPBatchLedger) ReserveRequest(round string) (string, error) {
	id := ""
	e := l.locked(func(f *lfpBatchFrame) (bool, error) {
		requests := 0
		counts := map[string]int{}
		index := -1
		for i, r := range f.State.Rounds {
			if r.hasUnknownOutcome() {
				return false, ErrLFPBudgetUnknown
			}
			requests += len(r.Requests)
			counts[r.Participant] += len(r.Requests)
			if r.ID == round {
				index = i
			}
		}
		if index < 0 {
			return false, ErrLFPBudget
		}
		r := &f.State.Rounds[index]
		if r.Diagnostic != nil {
			return false, ErrLFPBudget
		}
		spec := f.State.Spec
		if r.State != "reserved" || !time.Now().Before(r.DeadlineAt) {
			return false, ErrLFPBudgetUnknown
		}
		for _, q := range r.Requests {
			if q.State != "response" {
				return false, ErrLFPBudgetUnknown
			}
		}
		if len(r.Requests) >= spec.PerRoundRequests || requests >= spec.Total.Requests || counts[r.Participant] >= spec.Participants[r.Participant].Requests {
			return false, ErrLFPBudget
		}
		id = uuid.NewString()
		r.Requests = append(r.Requests, LFPBatchRequest{ID: id, State: "reserved", ReservedAt: time.Now().UTC()})
		return true, nil
	})
	return id, e
}
func (l *LFPBatchLedger) RecordRequest(round, request string, sent bool, status int, hash string, usage json.RawMessage) error {
	return l.locked(func(f *lfpBatchFrame) (bool, error) {
		for i := range f.State.Rounds {
			r := &f.State.Rounds[i]
			if r.ID != round {
				continue
			}
			if r.Diagnostic != nil || lfpDiagnosticProtects(f.State, r.ID) {
				return false, ErrLFPBudgetUnknown
			}
			for j := range r.Requests {
				q := &r.Requests[j]
				if q.ID != request {
					continue
				}
				if q.State == "response" {
					return false, ErrLFPBudgetUnknown
				}
				q.SentConfirmed = q.SentConfirmed || sent
				if status >= 100 && status <= 599 && len(hash) == 64 {
					q.State = "response"
					q.Status = status
					q.ResponseHash = hash
					q.Usage = usage
					q.SentConfirmed = true
				} else {
					q.State = "unknown"
				}
				return true, nil
			}
		}
		return false, ErrLFPBudgetUnknown
	})
}

// completed requires a native completion receipt. contained requires separate
// verified local process/checkpoint containment. Unknown provider requests are
// never made known merely by stopping local processes.
func (l *LFPBatchLedger) FinishRound(round, state string) error {
	if !containsToolString([]string{"completed", "contained", "unknown"}, state) {
		return ErrLFPBudget
	}
	return l.locked(func(f *lfpBatchFrame) (bool, error) {
		for i := range f.State.Rounds {
			r := &f.State.Rounds[i]
			if r.ID != round {
				continue
			}
			if r.Diagnostic != nil || lfpDiagnosticProtects(f.State, r.ID) {
				return false, ErrLFPBudgetUnknown
			}
			if r.State == "completed" || r.State == "contained" {
				if r.State == state {
					return false, nil
				}
				return false, ErrLFPBudgetUnknown
			}
			if state != "unknown" {
				for _, q := range r.Requests {
					if q.State != "response" {
						return false, ErrLFPBudgetUnknown
					}
				}
			}
			r.State = state
			return true, nil
		}
		return false, ErrLFPBudgetUnknown
	})
}
func (s LFPBatchSnapshot) Remaining(participant string) LFPBatchLimit {
	limit := s.Spec.Participants[participant]
	for _, r := range s.Rounds {
		if r.Participant == participant {
			limit.Rounds--
			limit.Requests -= len(r.Requests)
		}
	}
	return limit
}
func (l *LFPBatchLedger) String() string { return fmt.Sprintf("batch:%s", l.id) }

// Check is a non-consuming preflight for queue admission. ReserveRound and
// ReserveRequest remain the authoritative atomic spending operations.
func (l *LFPBatchLedger) Check(participant string, scope LFPBatchScope) error {
	snapshot, e := l.Snapshot()
	if e != nil {
		return e
	}
	if !snapshot.Spec.allows(scope) {
		return ErrLFPBudget
	}
	remaining := snapshot.Remaining(participant)
	if remaining.Rounds <= 0 || remaining.Requests <= 0 {
		return ErrLFPBudget
	}
	for _, round := range snapshot.Rounds {
		if round.hasUnknownOutcome() {
			return ErrLFPBudgetUnknown
		}
	}
	return nil
}
