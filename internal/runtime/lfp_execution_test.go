package runtime

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"agentflow/internal/domain"
)

type lfpTurnAuthority struct {
	LFPExecutionAuthority
	admission domain.PMAdmission
}

func (a lfpTurnAuthority) AuthorizeTool(context.Context, string) (domain.PMAdmission, error) {
	return a.admission, nil
}
func (a lfpTurnAuthority) ExecutionAccess(context.Context, string, string, string) (domain.PMAdmission, error) {
	return a.admission, nil
}

// A pre-dispatch write failure must not replace the previous worker's channel
// with an unowned channel, nor publish a new turn for idempotent replay.
func TestLFP02ExecutionTurnCommitFailure(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "records"), []byte("unavailable"), 0600); err != nil {
		t.Fatal(err)
	}
	a := domain.PMAdmission{ID: "admission", SubjectID: "actor", ProjectID: "project", State: "running"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	previousDone := make(chan struct{})
	close(previousDone)
	l := &lfpExecutionLive{record: LFPExecutionRecord{Admission: a, State: "ready", Turns: []LFPExecutionTurn{{Key: "first", State: "completed"}}}, ctx: ctx, cancel: cancel, turnDone: previousDone}
	s := &LFPExecutionService{config: LFPExecutionConfig{Root: root, AllowedSubjects: []string{a.SubjectID}, AllowedProjects: []string{a.ProjectID}}, authority: lfpTurnAuthority{admission: a}, sessions: map[string]*lfpExecutionLive{a.ID: l}}
	if _, err := s.Turn(context.Background(), "actor", a.ID, "next", "next turn"); err == nil {
		t.Fatal("turn accepted without durable journal")
	}
	if l.turnDone != previousDone || l.busy || len(l.record.Turns) != 1 || l.record.Turns[0].State != "completed" {
		t.Fatal("failed commit changed worker ownership or committed turns")
	}
	if ctx.Err() == nil || !l.record.Unknown || l.record.Contained || l.record.FailureCode != "EXECUTION_JOURNAL_FAILED" {
		t.Fatal("failed commit did not freeze and cancel the existing session")
	}
	if err := os.Remove(filepath.Join(root, "records")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "records"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Turn(context.Background(), "actor", a.ID, "next", "next turn"); err == nil {
		t.Fatal("failed submission silently replayed after storage restoration")
	}
}
