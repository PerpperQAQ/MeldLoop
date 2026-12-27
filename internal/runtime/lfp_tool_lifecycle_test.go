package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentflow/internal/domain"
)

// Real local subprocesses exercise pipe EOF, exit status and concurrent stop.
// These fixtures simulate Docker and never claim daemon/container acceptance.
func lfpToolCLI(t *testing.T, mode string) (*LFPToolDockerExecutor, LFPToolBinding) {
	t.Helper()
	root := lfpCanonical(t)
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(root, "docker-fixture")
	script := `#!/bin/sh
base=${0%/*}
case "$1" in
 create) if [ "$(cat "$base/mode")" = slow-exit17 ]; then sleep 1.1; fi; printf 'create\n' >> "$base/creates"; printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n';;
 start)
  printf started > "$base/spawned"
  case "$(cat "$base/mode")" in
   exit0) printf notification > "$base/notification"; printf 'fixture startup normal exit\n' >&2; exit 0;;
   exit17|slow-exit17) printf notification > "$base/notification"; printf 'Error response from daemon: fixture rejection\n' >&2; exit 17;;
   eof) printf notification > "$base/notification"; exec 1>&-; read -r ignored; exit 0;;
   blocked) read -r ignored; exit 0;;
   ready-exit) printf notification > "$base/notification"; printf '{"event":"ready"}\n'; touch "$base/ended"; exit 17;;
   ready-eof) printf '{"event":"ready"}\n'; read -r ignored; exec 1>&-; read -r ignored; exit 0;;
   flood) printf '{"event":"ready"}\n'; read -r ignored; i=0; while [ "$i" -lt 100 ]; do printf '{"event":"started","seq":1}\n'; i=$((i+1)); done; read -r ignored;;
   terminal) printf 'startup detail\n' >&2; printf '{"event":"ready"}\n'; read -r ignored; printf 'TASK-SECRET-POST-READY\n' >&2; touch "$base/ended"; printf '{"event":"exited","seq":1,"exit_code":0,"output":"ok"}\n'; exit 0;;
  esac;;
 inspect)
  if [ "$(cat "$base/mode")" = ready-exit ]; then
   while [ ! -f "$base/ended" ]; do sleep .01; done
   sleep .03
   cat "$base/running.json"
  elif [ -f "$base/ended" ]; then cat "$base/stopped.json"
  else cat "$base/running.json"; fi;;
 kill) touch "$base/ended";;
 *) exit 19;;
esac
`
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "mode"), []byte(mode), 0600); err != nil {
		t.Fatal(err)
	}
	a := &toolAuthority{a: domain.PMAdmission{ID: "00000000-0000-0000-0000-000000000003", ProjectID: "p", IssueID: "i", SubjectID: "s", ConnectionID: "c", AuthRevision: 1, Generation: 1, State: "running"}}
	e, err := NewLFPToolDockerExecutor(LFPToolDockerConfig{Root: root, Docker: cli, Image: LFPToolImage}, a)
	if err != nil {
		t.Fatal(err)
	}
	b := LFPToolBinding{Admission: a.a, ThreadID: "thread", TurnID: "turn"}
	ws, _ := e.Workspace(b.Admission.ID)
	for _, running := range []bool{true, false} {
		obj := map[string]any{"Id": strings.Repeat("a", 64), "Image": LFPToolImage,
			"Config":     map[string]any{"User": "0:0", "Labels": map[string]string{"ainative.lfv2.admission": b.Admission.ID, "ainative.lfv2.tool-policy": e.policyHash}, "Cmd": []string{"node", "/supervisor.cjs"}, "Entrypoint": []string{"docker-entrypoint.sh"}, "WorkingDir": "/workspace", "OpenStdin": true},
			"HostConfig": map[string]any{"NetworkMode": "none", "ReadonlyRootfs": true, "CapDrop": []string{"ALL"}, "CapAdd": []string{"SETUID", "SETGID"}, "SecurityOpt": []string{"no-new-privileges"}, "Memory": 512 * 1024 * 1024, "NanoCpus": 1000000000, "PidsLimit": 64},
			"Mounts":     []map[string]any{{"Source": ws, "Destination": "/workspace", "RW": true}, {"Source": e.supervisor, "Destination": "/supervisor.cjs", "RW": false}}, "State": map[string]any{"Running": running}}
		data, _ := json.Marshal([]any{obj})
		name := "stopped.json"
		if running {
			name = "running.json"
		}
		if err = os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if e.live != nil {
			e.live.release()
			select {
			case <-e.live.done:
			case <-time.After(time.Second):
				t.Error("CLI not reaped")
			}
		}
	})
	return e, b
}
func lfpToolWaitDone(t *testing.T, s *toolLive) {
	t.Helper()
	select {
	case <-s.done:
	case <-time.After(time.Second):
		t.Fatal("CLI exit not delivered")
	}
}
func TestLFP02ToolStartupLifecycle(t *testing.T) {
	for _, mode := range []string{"exit0", "exit17", "eof", "ready-exit", "slow-exit17"} {
		t.Run(mode, func(t *testing.T) {
			e, b := lfpToolCLI(t, mode)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			begin := time.Now()
			_, err := e.start(ctx, b, LFPToolOperation{CallID: "start"})
			returned := time.Now()
			notification, statErr := os.Stat(filepath.Join(e.config.Root, "notification"))
			if statErr != nil {
				t.Fatal("missing subprocess notification marker", statErr)
			}
			// The one-second promise begins at subprocess exit/EOF, not before
			// workspace fsync and container create. The two-second call deadline
			// remains unchanged and must not be the reason start returned.
			if !errors.Is(err, ErrLFPUnknown) || ctx.Err() != nil || returned.Sub(notification.ModTime()) > time.Second {
				t.Fatalf("early exit ignored: total=%s post_notification=%s %v", returned.Sub(begin), returned.Sub(notification.ModTime()), err)
			}
			if mode == "slow-exit17" && returned.Sub(begin) < time.Second {
				t.Fatal("slow preparation was not exercised")
			}
			t.Logf("startup timing: mode=%s total_ms=%.3f notification_to_return_ms=%.3f deadline_ms=2000", mode, float64(returned.Sub(begin).Microseconds())/1000, float64(returned.Sub(notification.ModTime()).Microseconds())/1000)
			s := e.live
			if mode == "eof" {
				s.release()
			}
			lfpToolWaitDone(t, s)
			if mode == "exit17" || mode == "ready-exit" || mode == "slow-exit17" {
				if s.cmd.ProcessState.ExitCode() != 17 {
					t.Fatal(s.waitErr)
				}
			}
			if mode == "exit0" && s.waitErr != nil {
				t.Fatal(s.waitErr)
			}
			// Both independent waiters see one receipt; nobody consumes it.
			var wg sync.WaitGroup
			for i := 0; i < 2; i++ {
				wg.Add(1)
				go func() { defer wg.Done(); <-s.done }()
			}
			wg.Wait()
			data, err := os.ReadFile(s.diagnostic.path)
			if err != nil || !strings.Contains(string(data), `"cli_exit"`) {
				t.Fatal("missing exit diagnostic", err)
			}
			info, _ := os.Stat(s.diagnostic.path)
			parent, _ := os.Stat(filepath.Dir(s.diagnostic.path))
			if info.Mode().Perm() != 0600 || parent.Mode().Perm() != 0700 {
				t.Fatal("public diagnostics")
			}
			t.Logf("%s returned unknown in %s with CLI exit %d", mode, time.Since(begin), s.cmd.ProcessState.ExitCode())
		})
	}
}
func TestLFP02ToolTerminalAndEOF(t *testing.T) {
	for _, mode := range []string{"terminal", "ready-eof"} {
		t.Run(mode, func(t *testing.T) {
			e, b := lfpToolCLI(t, mode)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			got, err := e.Dispatch(ctx, b, LFPToolOperation{CallID: "call", Tool: "meldloop_exec", Command: "fixture", TimeoutMS: 1000, YieldMS: 100})
			if mode == "ready-eof" {
				if !errors.Is(err, ErrLFPUnknown) || ctx.Err() != nil {
					t.Fatal("EOF waited for deadline", err)
				}
				return
			}
			if err != nil || got.Output != "ok" || got.Running {
				t.Fatal(got, err)
			}
			files, _ := filepath.Glob(filepath.Join(e.config.Root, "diagnostics", "*.jsonl"))
			if len(files) != 1 {
				t.Fatal(files)
			}
			raw, _ := os.ReadFile(files[0])
			if strings.Contains(string(raw), "TASK-SECRET-POST-READY") {
				t.Fatal("task stderr retained")
			}
		})
	}
}
func TestLFP02ToolConcurrentContainment(t *testing.T) {
	for _, mode := range []string{"blocked", "flood"} {
		t.Run(mode, func(t *testing.T) {
			e, b := lfpToolCLI(t, mode)
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			ended := make(chan error, 1)
			if mode == "flood" {
				s, err := e.start(ctx, b, LFPToolOperation{CallID: "flood"})
				if err != nil {
					t.Fatal(err)
				}
				if err = e.send(ctx, s, map[string]any{"action": "start"}); err != nil {
					t.Fatal(err)
				}
			} else {
				go func() {
					_, err := e.Dispatch(ctx, b, LFPToolOperation{CallID: "blocked", Tool: "meldloop_exec", YieldMS: 100})
					ended <- err
				}()
			}
			deadline := time.Now().Add(time.Second)
			for {
				if _, err := os.Stat(filepath.Join(e.config.Root, "spawned")); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("CLI not started")
				}
				time.Sleep(time.Millisecond)
			}
			watch, stopWatch := context.WithCancel(ctx)
			watchDone := make(chan error, 1)
			go func() { watchDone <- e.Watch(watch, b) }()
			stopWatch()
			isolates := make(chan error, 2)
			for i := 0; i < 2; i++ {
				go func() { isolates <- e.Isolate(ctx, b) }()
			}
			for i := 0; i < 2; i++ {
				select {
				case err := <-isolates:
					if err != nil {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal("concurrent containment blocked")
				}
			}
			select {
			case <-watchDone:
			case <-ctx.Done():
				t.Fatal("watch blocked")
			}
			if mode == "blocked" {
				select {
				case err := <-ended:
					if err == nil {
						t.Fatal("blocked call succeeded")
					}
				case <-ctx.Done():
					t.Fatal("dispatch blocked")
				}
			}
			if e.live != nil {
				t.Fatal("live transport retained")
			}
			if _, err := e.Dispatch(ctx, b, LFPToolOperation{Tool: "meldloop_exec"}); !errors.Is(err, ErrLFPToolDenied) {
				t.Fatal(fmt.Sprint("stopped admission restarted: ", err))
			}
		})
	}
}

func TestLFP02ToolStartupUnknownDoesNotRetry(t *testing.T) {
	e, b := lfpToolCLI(t, "exit17")
	router, err := NewLFPToolRouter(filepath.Join(e.config.Root, "router"), b, e.authority, e, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	call := LFPToolCall{CallID: "failed-start", ThreadID: b.ThreadID, TurnID: b.TurnID, Tool: "meldloop_exec", Arguments: json.RawMessage(`{"command":"printf never"}`)}
	for i := 0; i < 2; i++ {
		if _, err = router.Dispatch(context.Background(), call); !errors.Is(err, ErrLFPUnknown) {
			t.Fatalf("startup failure/replay must stay unknown: %v", err)
		}
	}
	creates, err := os.ReadFile(filepath.Join(e.config.Root, "creates"))
	if err != nil || string(creates) != "create\n" {
		t.Fatal("unknown task recreated", string(creates), err)
	}
}

func TestLFP02PreviousToolSupervisorRecovery(t *testing.T) {
	current, binding := lfpToolCLI(t, "terminal")
	original, err := os.ReadFile("testdata/lfp-original-tool-supervisor.cjs")
	if err != nil {
		t.Fatal(err)
	}
	// Replace only the temporary fixture to reproduce a controller from v1.
	if err := os.Remove(current.supervisor); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(current.supervisor, original, 0444); err != nil {
		t.Fatal(err)
	}
	upgraded, err := NewLFPToolDockerExecutor(current.config, current.authority)
	if err != nil {
		t.Fatal(err)
	}
	if upgraded.supervisor == current.supervisor || upgraded.supervisorPaths[lfpOriginalToolPolicyHash] != current.supervisor {
		t.Fatal("upgrade lost the original mount or selected it for new commands")
	}
	// The fixture's inspect response originally carries the current label and
	// the old mount. A mismatched label must fail even on this known mount.
	record := LFPToolContainer{AdmissionID: binding.Admission.ID, ContainerID: strings.Repeat("a", 64), PolicyHash: lfpOriginalToolPolicyHash}
	ctx := context.Background()
	if _, err := upgraded.inspect(ctx, &record); !errors.Is(err, ErrLFPUnknown) {
		t.Fatal("mismatched label", err)
	}
	path := filepath.Join(upgraded.config.Root, "stopped.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	oldInspect := strings.ReplaceAll(string(raw), current.policyHash, lfpOriginalToolPolicyHash)
	if err := os.WriteFile(path, []byte(oldInspect), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(upgraded.config.Root, "ended"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if running, err := upgraded.inspect(ctx, &record); err != nil || running {
		t.Fatal("legacy inspection", running, err)
	}
	record.State = "exited"
	if err := upgraded.save(record); err != nil {
		t.Fatal(err)
	}
	if err := upgraded.Isolate(ctx, binding); err != nil {
		t.Fatal("legacy containment", err)
	}
	saved, err := os.ReadFile(current.supervisor)
	if err != nil || string(saved) != string(original) {
		t.Fatal("legacy asset changed", err)
	}
}
