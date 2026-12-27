package runtime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func lfpBatchFixture(t *testing.T) (*LFPBatchLedger, LFPBatchScope) {
	t.Helper()
	scope := LFPBatchScope{ProjectID: "project", IssueID: "api", SubjectID: "A", ConnectionID: "personal", CredentialRef: "personal-codex", Model: "test-model"}
	spec := LFPBatchSpec{ID: "LF03-REAL-01", Authorization: "unit-test-only", Total: LFPBatchLimit{12, 96}, Participants: map[string]LFPBatchLimit{"executor": {10, 80}, "reviewer": {2, 16}}, PerRoundRequests: 8, RoundSeconds: 120, ProjectID: scope.ProjectID, IssueIDs: []string{"api", "web"}, SubjectIDs: []string{"A", "B"}, ConnectionID: scope.ConnectionID, CredentialRef: scope.CredentialRef, Model: scope.Model}
	dir := filepath.Join(t.TempDir(), "batch")
	if e := InitializeLFPBatch(dir, spec); e != nil {
		t.Fatal(e)
	}
	l, e := OpenLFPBatch(dir, spec.ID)
	if e != nil {
		t.Fatal(e)
	}
	return l, scope
}
func lfpBatchRoundWithRequests(t *testing.T, l *LFPBatchLedger, scope LFPBatchScope, participant, key string, n int) string {
	t.Helper()
	id, e := l.ReserveRound(participant, key, scope, time.Now().Add(120*time.Second))
	if e != nil {
		t.Fatal(e)
	}
	for i := 0; i < n; i++ {
		r, e := l.ReserveRequest(id)
		if e != nil {
			t.Fatal(e)
		}
		if e = l.RecordRequest(id, r, true, 200, toolHash([]byte("fixture response")), nil); e != nil {
			t.Fatal(e)
		}
	}
	return id
}
func TestLFP03BatchLimitsAndRestart(t *testing.T) {
	l, scope := lfpBatchFixture(t)
	for i := 0; i < 10; i++ {
		id := lfpBatchRoundWithRequests(t, l, scope, "executor", fmt.Sprint(i), 8)
		if _, e := l.ReserveRequest(id); !errors.Is(e, ErrLFPBudget) {
			t.Fatalf("ninth request: %v", e)
		}
		if e := l.FinishRound(id, "completed"); e != nil {
			t.Fatal(e)
		}
		var e error
		l, e = OpenLFPBatch(l.directory, "LF03-REAL-01")
		if e != nil {
			t.Fatal(e)
		}
	}
	if _, e := l.ReserveRound("executor", "over", scope, time.Now().Add(time.Minute)); !errors.Is(e, ErrLFPBudget) {
		t.Fatal(e)
	}
	snap, e := l.Snapshot()
	if e != nil {
		t.Fatal(e)
	}
	if snap.Remaining("executor") != (LFPBatchLimit{}) || snap.Remaining("reviewer") != (LFPBatchLimit{2, 16}) {
		t.Fatalf("shares: %+v", snap)
	}
	for i := 0; i < 2; i++ {
		id := lfpBatchRoundWithRequests(t, l, scope, "reviewer", fmt.Sprintf("review%d", i), 8)
		if e = l.FinishRound(id, "completed"); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = l.ReserveRound("reviewer", "over", scope, time.Now().Add(time.Minute)); !errors.Is(e, ErrLFPBudget) {
		t.Fatal(e)
	}
	if e = InitializeLFPBatch(l.directory, snap.Spec); e == nil {
		t.Fatal("reinitialization allowed")
	}
}
func TestLFP03BatchConcurrentPrecharge(t *testing.T) {
	l, scope := lfpBatchFixture(t)
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			other, e := OpenLFPBatch(l.directory, l.id)
			if e != nil {
				t.Error(e)
				return
			}
			if _, e = other.ReserveRound("executor", fmt.Sprint(i), scope, time.Now().Add(time.Minute)); e == nil {
				wins.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatal(wins.Load())
	}
	snap, e := l.Snapshot()
	if e != nil {
		t.Fatal(e)
	}
	round := snap.Rounds[0].ID
	wins.Store(0)
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			other, e := OpenLFPBatch(l.directory, l.id)
			if e != nil {
				t.Error(e)
				return
			}
			if _, e = other.ReserveRequest(round); e == nil {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatal(wins.Load())
	}
	snap, e = l.Snapshot()
	if e != nil {
		t.Fatal(e)
	}
	if len(snap.Rounds[0].Requests) != 1 {
		t.Fatal("lost charge")
	}
	if e = l.FinishRound(round, "contained"); !errors.Is(e, ErrLFPBudgetUnknown) {
		t.Fatal("unconfirmed provider refunded", e)
	}
	if _, e = l.ReserveRound("reviewer", "other", scope, time.Now().Add(time.Minute)); !errors.Is(e, ErrLFPBudgetUnknown) {
		t.Fatal("unknown did not block", e)
	}
	q := snap.Rounds[0].Requests[0]
	if e = l.RecordRequest(round, q.ID, true, 0, "", nil); e != nil {
		t.Fatal(e)
	}
	other, e := OpenLFPBatch(l.directory, l.id)
	if e != nil {
		t.Fatal(e)
	}
	snap, e = other.Snapshot()
	if e != nil {
		t.Fatal(e)
	}
	if snap.Remaining("executor") != (LFPBatchLimit{9, 79}) || !snap.Rounds[0].Requests[0].SentConfirmed {
		t.Fatal("unknown/refund lost")
	}
}
func TestLFP03BatchCorruptionFailsClosed(t *testing.T) {
	for _, kind := range []string{"missing", "truncate", "anchor", "perms", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			l, scope := lfpBatchFixture(t)
			id := lfpBatchRoundWithRequests(t, l, scope, "executor", "one", 1)
			if e := l.FinishRound(id, "completed"); e != nil {
				t.Fatal(e)
			}
			p := filepath.Join(l.directory, "journal.jsonl")
			switch kind {
			case "missing":
				os.Remove(p)
			case "truncate":
				b, _ := os.ReadFile(p)
				os.WriteFile(p, b[:len(b)-1], 0600)
			case "anchor":
				os.WriteFile(filepath.Join(l.directory, "anchor.json"), []byte("{}"), 0600)
			case "perms":
				os.Chmod(p, 0644)
			case "symlink":
				os.Rename(p, p+".old")
				os.Symlink(p+".old", p)
			}
			if _, e := l.ReserveRound("executor", "two", scope, time.Now().Add(time.Minute)); !errors.Is(e, ErrLFPBudgetUnknown) {
				t.Fatal(e)
			}
			if _, e := OpenLFPBatch(l.directory, l.id); !errors.Is(e, ErrLFPBudgetUnknown) {
				t.Fatal(e)
			}
		})
	}
}
func TestLFP03BatchScopeDeadlineAndFailures(t *testing.T) {
	l, scope := lfpBatchFixture(t)
	for _, bad := range []LFPBatchScope{{ProjectID: "wrong"}, {ProjectID: scope.ProjectID, IssueID: "wrong"}, {ProjectID: scope.ProjectID, IssueID: scope.IssueID, SubjectID: "C", ConnectionID: scope.ConnectionID, CredentialRef: scope.CredentialRef, Model: scope.Model}} {
		if _, e := l.ReserveRound("executor", "bad", bad, time.Now().Add(time.Minute)); !errors.Is(e, ErrLFPBudget) {
			t.Fatal(e)
		}
	}
	if _, e := l.ReserveRound("executor", "expired", scope, time.Now().Add(-time.Second)); !errors.Is(e, ErrLFPBudget) {
		t.Fatal(e)
	}
	id := lfpBatchRoundWithRequests(t, l, scope, "executor", "failure", 0)
	r, e := l.ReserveRequest(id)
	if e != nil {
		t.Fatal(e)
	}
	if e = l.RecordRequest(id, r, true, 500, toolHash([]byte("provider error")), nil); e != nil {
		t.Fatal(e)
	}
	if e = l.FinishRound(id, "unknown"); e != nil {
		t.Fatal(e)
	}
	if _, e = l.ReserveRound("executor", "blocked", scope, time.Now().Add(time.Minute)); !errors.Is(e, ErrLFPBudgetUnknown) {
		t.Fatal(e)
	}
	// Read-only containment has now confirmed the exact owned objects stopped.
	if e = l.FinishRound(id, "contained"); e != nil {
		t.Fatal(e)
	}
	snap, e := l.Snapshot()
	if e != nil {
		t.Fatal(e)
	}
	if snap.Remaining("executor") != (LFPBatchLimit{9, 79}) {
		t.Fatal("failed request refunded")
	}
}

func TestLFP10BatchTwoIssuesAndUnknownBlocksNewSpend(t *testing.T) {
	serial, scope := lfpBatchFixture(t)
	original, err := serial.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	spec := original.Spec
	spec.MaxActiveTasks = 2
	spec.IssueIDs = append(spec.IssueIDs, "preview")
	dir := filepath.Join(t.TempDir(), "two-slots")
	if err := InitializeLFPBatch(dir, spec); err != nil {
		t.Fatal(err)
	}
	ledger, err := OpenLFPBatch(dir, spec.ID)
	if err != nil {
		t.Fatal(err)
	}
	reserve := func(issue, key string) (string, error) {
		s := scope
		s.IssueID = issue
		return ledger.ReserveRound("executor", key, s, time.Now().Add(time.Minute))
	}
	a, err := reserve("api", "first")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reserve("api", "duplicate-writer"); !errors.Is(err, ErrLFPBudgetUnknown) {
		t.Fatal("second writer", err)
	}
	b, err := reserve("web", "second")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reserve("preview", "third"); !errors.Is(err, ErrLFPBudgetUnknown) {
		t.Fatal("third active", err)
	}
	req, err := ledger.ReserveRequest(a)
	if err != nil {
		t.Fatal(err)
	}
	if err = ledger.RecordRequest(a, req, true, 0, "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err = ledger.ReserveRequest(b); !errors.Is(err, ErrLFPBudgetUnknown) {
		t.Fatal("unknown peer allowed spend", err)
	}
	if err = ledger.FinishRound(b, "contained"); err != nil {
		t.Fatal(err)
	}
	if _, err := reserve("preview", "after-free"); !errors.Is(err, ErrLFPBudgetUnknown) {
		t.Fatal("unknown request allowed new round", err)
	}
}
