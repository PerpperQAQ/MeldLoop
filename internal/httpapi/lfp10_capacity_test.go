package httpapi

import (
	"agentflow/internal/domain"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Hold the local provider's final response after the real tool has written a
// workspace file. Both rounds must reach this point before a third is submitted.
func TestLFP10ApplicationTwoRunningThirdQueuedThenCancelled(t *testing.T) {
	a := newLFPApplication(t)
	issues := []string{a.f.issue}
	for _, title := range []string{"API", "Preview"} {
		id := a.f.mutation("A", "/projects/"+a.f.project+"/issues", map[string]any{"title": title}, 200, "").ResultID
		issues = append(issues, id)
	}
	runCheck := capacityCoordinationCheck(t, a, issues[0], issues[1])
	ledger := a.batchWithCapacity(issues, "gpt-5.2", 2)
	names := []string{"CAPACITY_PAGE", "CAPACITY_API", "CAPACITY_CANCEL", "CAPACITY_CONTROL"}
	reached := make(chan string, 2)
	gates := map[string]chan struct{}{names[0]: make(chan struct{}), names[1]: make(chan struct{})}
	releases := map[string]func(){}
	for name, gate := range gates {
		releases[name] = sync.OnceFunc(func() { close(gate) })
		defer releases[name]()
	}
	a.provider.mu.Lock()
	for _, name := range names {
		a.provider.plans[name] = []lfpApplicationStep{{"meldloop_exec", map[string]any{"command": fmt.Sprintf("printf %s > owner.txt", name), "yield_ms": 500}}}
	}
	a.provider.beforeFinal = func(ctx context.Context, marker string) {
		if gate := gates[marker]; gate != nil {
			select {
			case reached <- marker:
			case <-ctx.Done():
				return
			}
			select {
			case <-gate:
			case <-ctx.Done():
			}
		}
	}
	a.provider.mu.Unlock()
	ids := []string{a.enqueue03("A", issues[0], names[0], ""), a.enqueue03("A", issues[1], names[1], "")}
	arrivals := map[string]bool{}
	deadline := time.After(lfpApplicationCompletionBudget)
	for len(arrivals) < 2 {
		select {
		case name := <-reached:
			arrivals[name] = true
		case <-deadline:
			t.Fatal("both tools did not reach the provider barrier", a.task03("A", issues[0]), a.task03("A", issues[1]))
		}
	}
	containers := []string{}
	for i, issue := range issues[:2] {
		v := a.wait03("A", issue, ids[i], "running")
		rec := a.record(v.Execution.ID)
		data, err := os.ReadFile(filepath.Join(a.root, "controller/tools/workspaces", v.Execution.ID, "owner.txt"))
		if err != nil || string(data) != names[i] {
			t.Fatal("workspace proof", i, string(data), err)
		}
		containers = append(containers, rec.Model.ID)
	}
	running, err := exec.Command(lfpTestDocker(), "inspect", "--format", "{{.State.Running}}", containers[0], containers[1]).Output()
	if err != nil || containers[0] == containers[1] || strings.TrimSpace(string(running)) != "true\ntrue" {
		t.Fatal("two live containers", string(running), err)
	}
	third := issues[2]
	cancelled := a.enqueue03("A", third, names[2], "")
	a.wait03("A", third, cancelled, "queued")
	// Observe several live dispatcher ticks while both verified native runs are held.
	time.Sleep(time.Second)
	view := a.task03("A", third)
	if len(view.Commands) != 1 || view.Commands[0].State != "queued" || view.Execution != nil {
		t.Fatal("third escaped queue", view)
	}
	queued := view.Commands[0]
	runCheck()
	code, body := a.request("A", "POST", "/issues/"+third+"/execution-commands/"+cancelled+"/cancel", map[string]any{"expected_task_revision": view.Revision}, nil)
	if code != 200 {
		t.Fatal(code, string(body))
	}
	cancelReceipt := a.wait03("A", third, cancelled, "cancelled").Commands[0]
	control := a.enqueue03("A", third, names[3], "")
	a.wait03("A", third, control, "queued")
	releases[names[0]]()
	a.wait03("A", third, control, "completed")
	a.wait03("A", issues[1], ids[1], "running")
	releases[names[1]]()
	a.wait03("A", issues[1], ids[1], "completed")
	a.wait03("A", issues[0], ids[0], "completed")
	a.shutdown(false)
	a.start()
	view = a.wait03("A", third, cancelled, "cancelled")
	if len(view.Commands) != 2 || view.Commands[0].ExecutionID != "" || view.Commands[1].ID != control || view.Commands[1].State != "completed" {
		t.Fatal("unexpected restart readback", view)
	}
	snap, err := ledger.Snapshot()
	if err != nil || len(snap.Rounds) != 3 {
		t.Fatal("unexpected round count", len(snap.Rounds), err)
	}
	calls := map[string]int{}
	a.provider.mu.Lock()
	for _, call := range a.provider.calls {
		calls[call["marker"].(string)]++
	}
	a.provider.mu.Unlock()
	if calls[names[2]] != 0 || calls[names[0]] != 2 || calls[names[1]] != 2 || calls[names[3]] != 2 {
		t.Fatal("provider attribution", calls)
	}
	var preparations int64
	err = a.f.s.PMRepo.DB.Model(&domain.PMOperation{}).Where("action = ? AND resource = ? AND idempotency_key = ?", "execution.prepare", third, cancelled).Count(&preparations).Error
	if err != nil || preparations != 0 {
		t.Fatal("cancelled command prepared a writer", preparations, err)
	}
	lfpEvidence(t, a.out, "two-running-third-cancelled", map[string]any{
		"two_running_container_ids": containers, "docker_running": strings.Fields(string(running)),
		"issues": issues, "held_task_command_ids": ids,
		"queued": queued, "cancelled": cancelReceipt, "cancel_response": code,
		"cancelled_command_preparations": preparations, "restart_readback": view,
		"provider_calls": calls, "ledger": snap, "external_model_requests": 0,
	})
}
