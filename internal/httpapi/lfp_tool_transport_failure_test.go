package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	rt "agentflow/internal/runtime"
	"github.com/google/uuid"
)

func TestLFP02ToolDockerTransportFailures(t *testing.T) {
	for _, kind := range []string{"missing_bind_before_start", "inspect_unavailable_after_ready"} {
		t.Run(kind, func(t *testing.T) {
			root := os.Getenv("LFP02_FIXTURE_ROOT")
			python, err := exec.LookPath("python3")
			if err != nil {
				t.Fatal(err)
			}
			wrapper := filepath.Join(root, "transport-fault-"+uuid.NewString())
			// Injection affects one newly created tool fixture. Existing containers,
			// daemon state, policy and application deadlines are not modified.
			program := `import json,os,sys,subprocess,time
from pathlib import Path
self=Path(sys.argv[0]);mode=Path(str(self)+'.mode').read_text();args=sys.argv[1:];docker='/usr/local/bin/docker'
started=Path(str(self)+'.started');failed=Path(str(self)+'.failed')
def fault():
 failed.write_text(json.dumps({'at_ns':time.time_ns(),'monotonic_ns':time.monotonic_ns(),'container_id':args[-1]}))
if args[0]=='start':
 with started.open('a') as f:f.write('start\n')
 if mode=='missing_bind_before_start':
  obj=json.loads(subprocess.check_output([docker,'inspect',args[-1]]))[0]
  source=Path(next(m['Source'] for m in obj['Mounts'] if m['Destination']=='/supervisor.cjs'))
  assert source.is_relative_to(self.parent/'tools') and source.name=='tool-supervisor.cjs'
  assert source.read_text().startswith('// PID 1, mounted read-only;')
  source.rename(source.with_suffix('.injected-missing'))
  Path(str(self)+'.restore').write_text(str(source))
  fault()
if args[0]=='inspect' and started.exists() and mode=='inspect_unavailable_after_ready' and not failed.exists():
 fault()
 print('Cannot connect to the Docker daemon: injected metadata transport outage',file=sys.stderr)
 sys.exit(1)
os.execv(docker,[docker,*args])
`
			if err = os.WriteFile(wrapper, []byte("#!"+python+"\n"+program), 0700); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(wrapper+".mode", []byte(kind), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("LFP02_DOCKER_BINARY", wrapper)
			f := newLFPToolFixture(t)
			defer func() {
				if data, err := os.ReadFile(wrapper + ".restore"); err == nil {
					p := string(data)
					if err = os.Rename(strings.TrimSuffix(p, ".cjs")+".injected-missing", p); err != nil {
						t.Error(err)
					}
				}
			}()
			args, _ := json.Marshal(map[string]any{"command": "touch MUST_NOT_RUN"})
			call := rt.LFPToolCall{CallID: "transport-failure", ThreadID: f.b.ThreadID, TurnID: f.b.TurnID, Tool: "meldloop_exec", Arguments: args}
			// Independent reads begin when the wrapper records the injected fault.
			// Keep observations even on failure, before assertions can terminate.
			observed := make(chan map[string]any, 1)
			go func() {
				observed <- lfpObserveTransportStop(wrapper + ".failed")
			}()
			tick := time.Now()
			_, dispatchErr := f.r.Dispatch(context.Background(), call)
			returned := time.Now()
			elapsed := returned.Sub(tick)
			observation := <-observed
			observation["dispatch_elapsed_seconds"] = elapsed.Seconds()
			observation["dispatch_failed"] = dispatchErr != nil
			if at, ok := observation["fault_unix_ns"].(int64); ok {
				observation["fault_to_return_seconds"] = returned.Sub(time.Unix(0, at)).Seconds()
			}
			_, taskErr := os.Stat(filepath.Join(f.ws, "MUST_NOT_RUN"))
			observation["task_absent"] = os.IsNotExist(taskErr)
			lfpEvidence(t, f.out, "tool-transport-phases-"+kind, observation)
			if dispatchErr == nil || elapsed > 30*time.Second || observation["stopped"] != true || observation["task_absent"] != true {
				t.Fatal("transport boundary failed", observation, dispatchErr)
			}
			postFault, ok := observation["fault_to_return_seconds"].(float64)
			stopLatency, stopOK := observation["fault_to_stopped_seconds"].(float64)
			if !ok || !stopOK || postFault > 5 || stopLatency > 5 {
				t.Fatal("five-second fault containment/return failed", observation)
			}
			if _, err = f.r.Dispatch(context.Background(), call); err == nil {
				t.Fatal("unknown replay succeeded")
			}
			starts, _ := os.ReadFile(wrapper + ".started")
			if string(starts) != "start\n" {
				t.Fatal("unknown start resubmitted", string(starts))
			}
			if _, err = os.Stat(filepath.Join(f.ws, "MUST_NOT_RUN")); !os.IsNotExist(err) {
				t.Fatal("task ran after failed verification")
			}
			record := f.record(t)
			raw, err := exec.Command("/usr/local/bin/docker", "inspect", "--format", "{{json .State}}", record.ContainerID).Output()
			if err != nil {
				t.Fatal(err)
			}
			var state map[string]any
			if json.Unmarshal(raw, &state) != nil || state["Running"] != false {
				t.Fatal("failed tool still running")
			}
			// Wait only for the asynchronous diagnostic writer, never retry a tool call.
			var diagnostics []map[string]any
			deadline := time.Now().Add(time.Second)
			for {
				diagnostics = nil
				hasExit := false
				files, _ := filepath.Glob(filepath.Join(f.root, "diagnostics", "*.jsonl"))
				for _, path := range files {
					bytes, _ := os.ReadFile(path)
					for _, line := range strings.Split(strings.TrimSpace(string(bytes)), "\n") {
						var row map[string]any
						if json.Unmarshal([]byte(line), &row) != nil {
							continue
						}
						delete(row, "private_startup_stderr")
						diagnostics = append(diagnostics, row)
						if row["phase"] == "cli_exit" {
							hasExit = true
						}
					}
				}
				if hasExit {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("missing CLI exit receipt")
				}
				time.Sleep(time.Millisecond)
			}
			seenError := false
			for _, row := range diagnostics {
				if row["startup_stderr_bytes"].(float64) > 0 {
					seenError = true
				}
			}
			if !seenError {
				t.Fatal("daemon failure discarded")
			}
			lfpEvidence(t, f.out, "tool-transport-"+kind, map[string]any{"injected": true, "injection": kind, "elapsed_seconds": elapsed.Seconds(), "record": record, "state": state, "diagnostics": diagnostics, "start_attempts": 1, "automatic_resubmission": false, "task_executed": false, "real_model_calls": 0})
		})
	}
}

// The fault marker is written by a subprocess on this host. Wall timestamps
// correlate its injection with Go's return; the poll also records its own
// monotonic elapsed duration. Only the exact newly created container is read.
func lfpObserveTransportStop(marker string) map[string]any {
	begin := time.Now()
	result := map[string]any{"stopped": false}
	var fault struct {
		AtNS        int64  `json:"at_ns"`
		ContainerID string `json:"container_id"`
	}
	for time.Since(begin) < 30*time.Second {
		raw, e := os.ReadFile(marker)
		if e == nil && json.Unmarshal(raw, &fault) == nil && len(fault.ContainerID) == 64 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if fault.AtNS == 0 {
		result["error"] = "fault_not_observed"
		return result
	}
	detected := time.Now()
	result["fault_unix_ns"] = fault.AtNS
	result["detection_delay_ms"] = float64(detected.Sub(time.Unix(0, fault.AtNS)).Microseconds()) / 1000
	result["container_id"] = fault.ContainerID
	deadline := time.Unix(0, fault.AtNS).Add(5 * time.Second)
	var samples []map[string]any
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		raw, e := exec.CommandContext(ctx, "/usr/local/bin/docker", "inspect", "--format", "{{json .State}}", fault.ContainerID).Output()
		cancel()
		now := time.Now()
		row := map[string]any{"at": now.UTC(), "elapsed_seconds": now.Sub(detected).Seconds(), "read_error": e != nil}
		var state map[string]any
		if e == nil && json.Unmarshal(raw, &state) == nil {
			row["state"] = state
		}
		samples = append(samples, row)
		if e == nil && state["Running"] == false {
			result["stopped"] = true
			result["fault_to_stopped_seconds"] = now.Sub(time.Unix(0, fault.AtNS)).Seconds()
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	result["samples"] = samples
	return result
}
