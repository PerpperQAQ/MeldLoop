package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Run using the dedicated live-cut drill wrapper. The tool writes real dirty
// code, acknowledges a cut between atomic revisions and resumes the same run.
func TestLFP10LiveCutReadback(t *testing.T) {
	helper := os.Getenv("LFP_LIVE_CUT_HELPER")
	if helper == "" {
		t.Skip("requires the live-cut isolated MySQL and restore databases")
	}
	a := newLFPApplication(t)
	issue := a.f.issue
	a.batchWithCapacity([]string{issue}, "gpt-5.2", 1, true)
	const writer = `set -eu
write_version() { printf 'export const version = [%s, %s];\n' "$1" "$2" > .revision.tmp && mv .revision.tmp version.js; }
n=0
for epoch in 1 2; do
  if [ "$epoch" = 1 ]; then gate=.phase2; else gate=.hold; fi
  while [ ! -f "$gate" ]; do n=$((n+1)); write_version "$epoch" "$n"; sleep .05; done
done
: > .held
while [ ! -f .finish ]; do sleep .025; done
write_version 3 "$((n+1))"`
	reached := make(chan struct{}, 1)
	release := make(chan struct{})
	releaseProvider := sync.OnceFunc(func() { close(release) })
	defer releaseProvider()
	a.provider.mu.Lock()
	a.provider.plans["LIVE_CUT_WRITER"] = []lfpApplicationStep{{"meldloop_exec", map[string]any{"command": writer, "yield_ms": 100, "timeout_ms": 30000}}}
	a.provider.beforeFinal = func(ctx context.Context, marker string) {
		select {
		case reached <- struct{}{}:
		case <-ctx.Done():
			return
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	a.provider.mu.Unlock()
	command := a.enqueue03("A", issue, "LIVE_CUT_WRITER", "")
	select {
	case <-reached:
	case <-time.After(lfpApplicationStartupBudget):
		t.Fatal("tool did not start")
	}
	task := a.wait03("A", issue, command, "running")
	id := task.Execution.ID
	ws := filepath.Join(a.root, "controller/tools/workspaces", id)
	defer func() {
		_ = os.WriteFile(filepath.Join(ws, ".finish"), nil, 0600)
		_ = os.WriteFile(filepath.Join(ws, ".phase2"), nil, 0600)
		_ = os.WriteFile(filepath.Join(ws, ".hold"), nil, 0600)
	}()
	version := func(epoch, after int) int {
		t.Helper()
		for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); {
			b, _ := os.ReadFile(filepath.Join(ws, "version.js"))
			var v, n int
			if _, err := fmt.Sscanf(string(b), "export const version = [%d, %d];", &v, &n); err == nil && v == epoch && n > after {
				return n
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("no revision for epoch %d after %d", epoch, after)
		return 0
	}
	gate := func(name string) {
		t.Helper()
		if e := os.WriteFile(filepath.Join(ws, name), nil, 0600); e != nil {
			t.Fatal(e)
		}
	}
	comment := func(epoch int) string {
		t.Helper()
		code, b := a.request("A", "POST", "/issues/"+issue+"/comments", map[string]any{"expected_revision": a.f.revision(), "text": fmt.Sprintf("live-cut-epoch-%d", epoch)}, map[string]string{"Idempotency-Key": uuid.NewString()})
		var op struct {
			Data struct {
				ID string `json:"result_id"`
			} `json:"data"`
		}
		if code != 200 || json.Unmarshal(b, &op) != nil || op.Data.ID == "" {
			t.Fatal(code, string(b))
		}
		return op.Data.ID
	}
	run := func(step string, args ...string) {
		t.Helper()
		argv := []string{helper, step, a.root, a.f.project, issue, id, command}
		out, e := exec.Command(os.Getenv("LFP_LIVE_CUT_PYTHON"), append(argv, args...)...).CombinedOutput()
		if e != nil {
			t.Fatalf("%s: %v\n%s", step, e, out)
		}
	}
	first := version(1, 0)
	second := version(1, first)
	c1 := comment(1)
	run("early")
	c2 := comment(2)
	queued := a.enqueue03("A", issue, "CUT_MARKER_TWO", "")
	a.wait03("A", issue, queued, "queued")
	gate(".phase2")
	third := version(2, second)
	fourth := version(2, third)
	run("live")
	start := time.Now()
	gate(".hold")
	for {
		if _, e := os.Stat(filepath.Join(ws, ".held")); e == nil {
			break
		}
		if time.Since(start) > 3*time.Second {
			t.Fatal("no cut acknowledgement")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cut := version(2, third)
	run("capture", queued)
	c3 := comment(3)
	code, b := a.request("A", "POST", "/issues/"+issue+"/execution-commands/"+queued+"/cancel", map[string]any{"expected_task_revision": a.task03("A", issue).Revision}, nil)
	if code != 200 {
		t.Fatal(code, string(b))
	}
	gate(".finish")
	end := version(3, cut)
	elapsed := time.Since(start)
	releaseProvider()
	a.wait03("A", issue, command, "completed")
	a.wait03("A", issue, queued, "cancelled")
	a.provider.mu.Lock()
	before := len(a.provider.calls)
	a.provider.mu.Unlock()
	if before != 2 {
		t.Fatalf("source model calls %d", before)
	}
	run("restore", queued, c1, c2, c3, fmt.Sprint(cut))
	a.provider.mu.Lock()
	after := len(a.provider.calls)
	a.provider.mu.Unlock()
	if before != after {
		t.Fatal("unexpected request during restore")
	}
	lfpEvidence(t, a.out, "source-"+filepath.Base(a.root), map[string]any{"project": a.f.project, "issue": issue, "execution": id, "thread": task.Execution.ThreadID, "running_command": command, "queued_command": queued, "comment_ids": []string{c1, c2, c3}, "observed_revisions": []int{first, second, third, fourth, cut, end}, "hold_to_next_write_ms": elapsed.Milliseconds(), "local_model_calls_before_readback": before, "local_model_calls_after_readback": after, "source_final_state": a.record(id).State, "source_final_code": strings.TrimSpace(string(mustReadLiveCode(t, ws)))})
}
func mustReadLiveCode(t *testing.T, ws string) []byte {
	t.Helper()
	b, e := os.ReadFile(filepath.Join(ws, "version.js"))
	if e != nil {
		t.Fatal(e)
	}
	return b
}
