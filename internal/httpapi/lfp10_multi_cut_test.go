package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Both tools update two files in place. The hold acknowledgement is emitted
// only after both writes, so delaying one writer also delays the project cut.
func TestLFP10MultiWriterRecoveryView(t *testing.T) {
	runTwoWriterRestore(t, os.Getenv("CUT_MULTI_HELPER"), false)
}

func TestLFP10ScheduledWriterRestore(t *testing.T) {
	runTwoWriterRestore(t, os.Getenv("CUT_SCHEDULED_HELPER"), true)
}

func runTwoWriterRestore(t *testing.T, helper string, scheduled bool) {
	t.Helper()
	if helper == "" {
		t.Skip("requires isolated restore drill")
	}
	a := newLFPApplication(t)
	issues := []string{a.f.issue}
	for _, name := range []string{"API changes", "Queued check"} {
		issues = append(issues, a.f.mutation("A", "/projects/"+a.f.project+"/issues", map[string]any{"title": name}, 200, "").ResultID)
	}
	a.batchWithCapacity(issues, "gpt-5.2", 2, true)
	writer := `set -eu
n=0
while [ ! -e .finish ]; do
 n=$((n+1))
 printf '%s\n' "$n" > schema.rev
 sleep .04
 printf '%s\n' "$n" > client.rev
 if [ -f .hold ]; then
    printf '%s\n' "$n" > .held
    while [ -e .hold ] && [ ! -e .finish ]; do sleep .02; done
 fi
 sleep .03
done`
	if scheduled {
		// No backup hooks in either writer. Each publishes a multi-file revision by rename.
		writer = `set -eu
n=0
while [ ! -e .finish ]; do
 n=$((n+1))
 mkdir -p .next
 printf '%s\n' "$n" > .next/schema.rev
 printf '%s\n' "$n" > .next/client.rev
 mv .next "release-$n"
 printf '%s\n' "$n" > current.tmp
 mv current.tmp current.rev
 sleep .6
done`
	}
	ready := make(chan string, 2)
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	names := []string{"DUAL_WRITER_PAGE", "DUAL_WRITER_API"}
	a.provider.mu.Lock()
	for _, name := range names {
		a.provider.plans[name] = []lfpApplicationStep{{"meldloop_exec", map[string]any{"command": writer, "yield_ms": 100, "timeout_ms": 30000}}}
	}
	a.provider.beforeFinal = func(ctx context.Context, marker string) {
		select {
		case ready <- marker:
		case <-ctx.Done():
			return
		}
		select {
		case <-gate:
		case <-ctx.Done():
		}
	}
	a.provider.mu.Unlock()
	commands := []string{a.enqueue03("A", issues[0], names[0], ""), a.enqueue03("A", issues[1], names[1], "")}
	reached := map[string]bool{}
	deadline := time.After(lfpApplicationStartupBudget)
	for len(reached) < 2 {
		select {
		case name := <-ready:
			reached[name] = true
		case <-deadline:
			t.Fatal("writers failed to start")
		}
	}
	executions := []string{}
	for i, issue := range issues[:2] {
		task := a.wait03("A", issue, commands[i], "running")
		executions = append(executions, task.Execution.ID)
	}
	commands = append(commands, a.enqueue03("A", issues[2], "QUEUED_AT_RECOVERY_POINT", ""))
	a.wait03("A", issues[2], commands[2], "queued")
	data, _ := json.Marshal(map[string]any{"project": a.f.project, "issues": issues, "executions": executions, "commands": commands, "owner": a.f.actors["A"].id, "outsider": a.f.actors["C"].id})
	control := t.TempDir()
	makeHelper := func(step string) *exec.Cmd {
		t.Helper()
		cmd := exec.Command(os.Getenv("LFP_LIVE_CUT_PYTHON"), helper, step, a.root, string(data))
		cmd.Env = append(os.Environ(), "CUT_OWNER_TOKEN="+a.f.actors["A"].token, "CUT_OUTSIDER_TOKEN="+a.f.actors["C"].token, "CUT_CONTROL="+control)
		return cmd
	}
	call := func(step string) {
		t.Helper()
		cmd := makeHelper(step)
		if b, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("%s: %v\n%s", step, e, b)
		}
	}
	if !scheduled {
		call("prepare")
	}
	comments := []string{}
	for _, issue := range issues[:2] {
		op := a.f.mutation("A", "/issues/"+issue+"/comments", map[string]any{"text": "multi-cut window"}, 200, "")
		comments = append(comments, op.ResultID)
	}
	cancelQueued := func() {
		t.Helper()
		task := a.task03("A", issues[2])
		code, body := a.request("A", "POST", "/issues/"+issues[2]+"/execution-commands/"+commands[2]+"/cancel", map[string]any{"expected_task_revision": task.Revision}, nil)
		if code != 200 {
			t.Fatal(code, string(body))
		}
	}
	if scheduled {
		// The member keeps writing while the external backup process runs. On
		// the second slot, cancel the third command during its first DB export.
		cmd := makeHelper("capture")
		var output bytes.Buffer
		cmd.Stdout, cmd.Stderr = &output, &output
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		defer cmd.Process.Kill()
		ticker := time.NewTicker(110 * time.Millisecond)
		defer ticker.Stop()
		cancelled := false
		writes := 0
	captureLoop:
		for {
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("capture: %v\n%s", err, output.String())
				}
				break captureLoop
			case <-ticker.C:
				a.f.mutation("A", "/issues/"+issues[0]+"/comments", map[string]any{"text": "scheduled comment"}, 200, "")
				writes++
				if !cancelled {
					_, err := os.Stat(filepath.Join(control, "export-started"))
					if err == nil {
						cancelQueued()
						if err := os.WriteFile(filepath.Join(control, "cancelled"), nil, 0600); err != nil {
							t.Fatal(err)
						}
						cancelled = true
					} else if !os.IsNotExist(err) {
						t.Fatal(err)
					}
				}
			}
		}
		if !cancelled || writes < 3 {
			t.Fatalf("capture cancelled=%t concurrent writes=%d", cancelled, writes)
		}
	} else {
		call("capture")
		cancelQueued()
	}
	later := a.f.mutation("A", "/issues/"+issues[0]+"/comments", map[string]any{"text": "after cut"}, 200, "").ResultID
	if !scheduled {
		call("view")
	}
	for _, id := range executions {
		if e := os.WriteFile(filepath.Join(a.root, "controller/tools/workspaces", id, ".finish"), nil, 0600); e != nil {
			t.Fatal(e)
		}
	}
	release()
	for i, issue := range issues[:2] {
		a.wait03("A", issue, commands[i], "completed")
	}
	a.wait03("A", issues[2], commands[2], "cancelled")
	a.provider.mu.Lock()
	counts := map[string]int{}
	for _, c := range a.provider.calls {
		counts[c["marker"].(string)]++
	}
	a.provider.mu.Unlock()
	if counts[names[0]] != 2 || counts[names[1]] != 2 || len(counts) != 2 {
		t.Fatal(counts)
	}
	lfpEvidence(t, a.out, "source-"+filepath.Base(a.root), map[string]any{"local_provider_calls": counts, "source_command_states": []string{"completed", "completed", "cancelled"}, "cut_comments": comments, "later_comment": later})
}
