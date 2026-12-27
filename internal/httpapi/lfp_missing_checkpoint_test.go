package httpapi

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestS11MissingNativeState(t *testing.T) {
	a := newLFPApplication(t)
	issue := a.f.issue
	a.batch03([]string{issue})
	a.provider.mu.Lock()
	a.provider.plans["HISTORY_START"] = nil
	a.provider.plans["HISTORY_RESUME"] = nil
	a.provider.mu.Unlock()
	first := a.enqueue03("A", issue, "HISTORY_START", "")
	before := a.wait03("A", issue, first, "completed")
	if before.Execution == nil || before.Execution.ThreadID == "" {
		t.Fatal("first task failed to establish a native thread")
	}
	a.stopTask03("A", issue)
	original := before.Execution
	checkpoint := filepath.Join(a.root, "controller", "checkpoints", original.ID)
	seed, err := os.ReadFile(filepath.Join(checkpoint, "workspace", "seed.txt"))
	if err != nil || string(seed) != "registered-seed" {
		t.Fatal("workspace not available", err)
	}
	if err := os.Rename(filepath.Join(checkpoint, "native"), filepath.Join(a.root, "parked-native")); err != nil {
		t.Fatal(err)
	}
	callCount := func() int {
		a.provider.mu.Lock()
		defer a.provider.mu.Unlock()
		return len(a.provider.calls)
	}
	initialCalls := callCount()
	second := a.enqueue03("A", issue, "HISTORY_RESUME", "")
	for deadline := time.Now().Add(35 * time.Second); time.Now().Before(deadline); {
		view := a.task03("A", issue)
		for _, command := range view.Commands {
			if command.ID != second {
				continue
			}
			switch command.State {
			case "completed":
				t.Fatal("missing native history reported as completed")
			case "denied":
				if command.FailureCode != "RESUME_CHECKPOINT_UNAVAILABLE" || view.Execution.ID != original.ID {
					t.Fatal("missing reason or original binding", command)
				}
				if callCount() != initialCalls {
					t.Fatal("fresh provider request after incomplete checkpoint")
				}
				t.Logf("previous_execution=%s thread=%s workspace_sha256=%x second_command=%s state=%s provider_calls_before_and_after=%d", original.ID, original.ThreadID, sha256.Sum256(seed), second, command.State, initialCalls)
				if err := os.Rename(filepath.Join(a.root, "parked-native"), filepath.Join(checkpoint, "native")); err != nil {
					t.Fatal(err)
				}
				a.shutdown(false)
				a.start()
				restoredTask := a.task03("A", issue)
				if len(restoredTask.Commands) != 2 || restoredTask.Commands[1].FailureCode != command.FailureCode {
					t.Fatal("failure record lost at restart")
				}
				third := a.enqueue03("A", issue, "HISTORY_RESUME", "")
				restored := a.wait03("A", issue, third, "completed")
				if restored.Execution.ThreadID != original.ThreadID || restored.Execution.Generation != original.Generation+1 {
					t.Fatal("original native thread or generation mismatch")
				}
				t.Logf("restored_execution=%s original_thread_confirmed=true generation=%d", restored.Execution.ID, restored.Execution.Generation)
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("missing checkpoint did not produce a terminal indication", a.task03("A", issue))
}
