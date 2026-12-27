package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentflow/internal/domain"
)

type toolAuthority struct {
	mu     sync.Mutex
	a      domain.PMAdmission
	err    error
	calls  int
	denyAt int
}

func (a *toolAuthority) AuthorizeTool(ctx context.Context, _ string) (domain.PMAdmission, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls++
	if ctx.Err() != nil {
		return domain.PMAdmission{}, ctx.Err()
	}
	if a.denyAt > 0 && a.calls >= a.denyAt {
		return domain.PMAdmission{}, ErrLFPToolDenied
	}
	return a.a, a.err
}

type toolExecutor struct {
	calls, isolations int
	run               func(context.Context) (LFPToolResult, error)
}

func (e *toolExecutor) Dispatch(ctx context.Context, _ LFPToolBinding, _ LFPToolOperation) (LFPToolResult, error) {
	e.calls++
	if e.run != nil {
		return e.run(ctx)
	}
	return LFPToolResult{Output: "executed", ExitCode: 0}, nil
}
func (e *toolExecutor) Isolate(context.Context, LFPToolBinding) error { e.isolations++; return nil }

func toolFixture(t *testing.T, root string) (*LFPToolRouter, *toolAuthority, *toolExecutor, LFPToolCall) {
	t.Helper()
	if root == "" {
		root = lfpCanonical(t)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	a := &toolAuthority{a: domain.PMAdmission{ID: "00000000-0000-0000-0000-000000000001", ProjectID: "p", IssueID: "i", SubjectID: "s", ConnectionID: "c", AuthRevision: 1, Generation: 1, State: "running"}}
	e := &toolExecutor{}
	r, err := NewLFPToolRouter(root, LFPToolBinding{a.a, "thread", "turn"}, a, e, time.Second)
	if err != nil {
		info, _ := os.Stat(root)
		t.Fatalf("constructor: %v; root=%q mode=%v id=%v", err, root, info.Mode(), lfpID.MatchString(a.a.ID))
	}
	c := LFPToolCall{CallID: "call-1", ThreadID: "thread", TurnID: "turn", Tool: "meldloop_exec", Arguments: json.RawMessage(`{"command":"printf ok"}`)}
	return r, a, e, c
}

func TestLFP02ToolRouterReplayAndBinding(t *testing.T) {
	r, _, e, c := toolFixture(t, "")
	for i := 0; i < 2; i++ {
		out, err := r.Dispatch(context.Background(), c)
		if err != nil || out.Output != "executed" {
			t.Fatal(out, err)
		}
	}
	if e.calls != 1 {
		t.Fatal("replay executed twice", e.calls)
	}
	c.Arguments = json.RawMessage(`{"command":"different"}`)
	if _, err := r.Dispatch(context.Background(), c); !errors.Is(err, ErrLFPUnknown) {
		t.Fatal(err)
	}
	if e.calls != 1 {
		t.Fatal("changed replay dispatched")
	}
}

func TestLFP02ToolRouterClosedSchema(t *testing.T) {
	for _, name := range []string{"exec_command", "apply_patch", "write_stdin", "mcp__server__tool", "spawn_agent", "shell", "command/exec", "meldloop_apply_patch", "meldloop_write_stdin"} {
		t.Run(name, func(t *testing.T) {
			r, _, e, c := toolFixture(t, "")
			c.Tool = name
			if _, err := r.Dispatch(context.Background(), c); !errors.Is(err, ErrLFPToolDenied) || e.calls != 0 {
				t.Fatal(err, e.calls)
			}
		})
	}
	for _, args := range []string{`{"command":"ok","cwd":"/tmp"}`, `{"command":"ok","env":{"KEY":"value"}}`, `{"command":"ok","admission_id":"other"}`, `null`, `{"command":""}`, `{"command":"ok"} {}`, `{"command":9}`} {
		r, _, e, c := toolFixture(t, "")
		c.Arguments = json.RawMessage(args)
		if _, err := r.Dispatch(context.Background(), c); !errors.Is(err, ErrLFPToolDenied) || e.calls != 0 {
			t.Fatal(args, err, e.calls)
		}
	}
	for _, field := range []string{"thread", "turn", "namespace", "call"} {
		r, _, e, c := toolFixture(t, "")
		switch field {
		case "thread":
			c.ThreadID = "other"
		case "turn":
			c.TurnID = "other"
		case "namespace":
			s := "mcp"
			c.Namespace = &s
		case "call":
			c.CallID = ""
		}
		if _, err := r.Dispatch(context.Background(), c); !errors.Is(err, ErrLFPToolDenied) || e.calls != 0 {
			t.Fatal(field, err)
		}
	}
}

func TestLFP02ToolRouterRPCBoundary(t *testing.T) {
	r, _, e, c := toolFixture(t, "")
	raw, _ := json.Marshal(c)
	for _, method := range []string{"command/exec", "thread/shellCommand", "item/commandExecution/requestApproval", "item/fileChange/requestApproval", ""} {
		if _, err := r.DispatchAppServer(context.Background(), method, raw); !errors.Is(err, ErrLFPToolDenied) || e.calls != 0 {
			t.Fatal(method, err)
		}
	}
	if _, err := r.DispatchAppServer(context.Background(), "item/tool/call", append(raw, []byte(` {}`)...)); !errors.Is(err, ErrLFPToolDenied) {
		t.Fatal(err)
	}
	if _, err := r.DispatchAppServer(context.Background(), "item/tool/call", raw); err != nil || e.calls != 1 {
		t.Fatal(err, e.calls)
	}
}

func TestLFP02ToolRouterAuthorityFailures(t *testing.T) {
	for _, kind := range []string{"unavailable", "revision", "generation", "connection", "subject", "project", "issue", "unknown", "terminated", "revoked-replay"} {
		t.Run(kind, func(t *testing.T) {
			r, a, e, c := toolFixture(t, "")
			if kind == "revoked-replay" {
				if _, err := r.Dispatch(context.Background(), c); err != nil {
					t.Fatal(err)
				}
			}
			before := e.calls
			switch kind {
			case "unavailable", "revoked-replay":
				a.err = errors.New("authority unavailable")
			case "revision":
				a.a.AuthRevision++
			case "generation":
				a.a.Generation++
			case "connection":
				a.a.ConnectionID = "other"
			case "subject":
				a.a.SubjectID = "other"
			case "project":
				a.a.ProjectID = "other"
			case "issue":
				a.a.IssueID = "other"
			default:
				a.a.State = kind
			}
			if _, err := r.Dispatch(context.Background(), c); !errors.Is(err, ErrLFPToolDenied) || e.calls != before {
				t.Fatal(err, e.calls)
			}
		})
	}
}

func TestLFP02ToolRouterRecheckAfterIntent(t *testing.T) {
	r, a, e, c := toolFixture(t, "")
	a.denyAt = 2
	if _, err := r.Dispatch(context.Background(), c); !errors.Is(err, ErrLFPUnknown) || e.calls != 0 || e.isolations != 1 {
		t.Fatal(err, e.calls, e.isolations)
	}
}

func TestLFP02ToolRouterFaultsFreezeNextCall(t *testing.T) {
	for _, kind := range []string{"error", "panic", "timeout", "revoked-during-dispatch", "oversize"} {
		t.Run(kind, func(t *testing.T) {
			r, a, e, c := toolFixture(t, "")
			if kind == "timeout" {
				r.timeout = 100 * time.Millisecond
			}
			e.run = func(ctx context.Context) (LFPToolResult, error) {
				switch kind {
				case "error":
					return LFPToolResult{}, errors.New("lost response")
				case "panic":
					panic("executor failed")
				case "timeout":
					<-ctx.Done()
					return LFPToolResult{}, ctx.Err()
				case "revoked-during-dispatch":
					a.err = ErrLFPToolDenied
					return LFPToolResult{Output: "private"}, nil
				default:
					return LFPToolResult{Output: string(make([]byte, (1<<20)+1))}, nil
				}
			}
			out, err := r.Dispatch(context.Background(), c)
			if !errors.Is(err, ErrLFPUnknown) || out.Output != "" || e.calls != 1 || e.isolations != 1 {
				t.Fatal(err, e.calls, e.isolations)
			}
			a.err = nil
			c.CallID = "next-call"
			if _, err = r.Dispatch(context.Background(), c); !errors.Is(err, ErrLFPUnknown) || e.calls != 1 {
				t.Fatal("unknown allowed new writer", err, e.calls)
			}
		})
	}
}

func TestLFP02ToolRouterWaitCancellation(t *testing.T) {
	r, _, e, c := toolFixture(t, "")
	unlock, err := r.lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err = r.Dispatch(ctx, c); !errors.Is(err, context.DeadlineExceeded) || e.calls != 0 {
		t.Fatal(err)
	}
}

func TestLFP02ToolRouterCorruptJournal(t *testing.T) {
	r, _, e, c := toolFixture(t, "")
	if err := os.WriteFile(r.path(".tool-state.json"), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Dispatch(context.Background(), c); !errors.Is(err, ErrLFPUnknown) || e.calls != 0 {
		t.Fatal(err)
	}
}

func TestLFP02ToolRouterKilledController(t *testing.T) {
	if root := os.Getenv("LFP_ROUTER_KILL_TEST_ROOT"); root != "" {
		r, _, e, c := toolFixture(t, root)
		e.run = func(ctx context.Context) (LFPToolResult, error) {
			if err := os.WriteFile(filepath.Join(root, "started"), []byte("ready"), 0600); err != nil {
				panic(err)
			}
			<-ctx.Done()
			return LFPToolResult{}, ctx.Err()
		}
		r.timeout = 30 * time.Second
		_, _ = r.Dispatch(context.Background(), c)
		return
	}
	root := lfpCanonical(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestLFP02ToolRouterKilledController$")
	cmd.Env = append(os.Environ(), "LFP_ROUTER_KILL_TEST_ROOT="+root)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(root, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child never reached dispatch")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	r, _, e, c := toolFixture(t, root)
	for _, id := range []string{c.CallID, "new-call"} {
		c.CallID = id
		if _, err := r.Dispatch(context.Background(), c); !errors.Is(err, ErrLFPUnknown) || e.calls != 0 {
			t.Fatal("crash resumed dispatch", err)
		}
	}
}

func TestLFP02CorrectableExecOutputLimit(t *testing.T) {
	r, a, e, call := toolFixture(t, "")
	ctx := context.Background()
	call.Arguments = json.RawMessage(`{"command":"printf ok","max_output_chars":18000}`)
	for i := 0; i < 2; i++ {
		out, err := r.Dispatch(ctx, call)
		if err != nil || out.ExitCode != 2 || !strings.Contains(out.Output, "Remove that field") || e.calls != 0 {
			t.Fatal(out, err, e.calls)
		}
	}
	call.Arguments = json.RawMessage(`{"command":"printf ok"}`)
	if _, err := r.Dispatch(ctx, call); !errors.Is(err, ErrLFPUnknown) || e.calls != 0 {
		t.Fatal("changed call ID replay", err, e.calls)
	}
	call.CallID = "corrected"
	if out, err := r.Dispatch(ctx, call); err != nil || out.ExitCode != 0 || e.calls != 1 {
		t.Fatal(out, err, e.calls)
	}
	call.CallID = "revoked"
	call.Arguments = json.RawMessage(`{"command":"printf ok","max_output_chars":1}`)
	a.err = ErrLFPToolDenied
	if _, err := r.Dispatch(ctx, call); !errors.Is(err, ErrLFPToolDenied) || e.calls != 1 {
		t.Fatal("revocation lost", err, e.calls)
	}
}
