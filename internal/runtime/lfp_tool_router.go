package runtime

// This controller is deliberately NOT installed in the public PM router. Native
// capability stays false until the separate model process, executor lifeline and
// every enabled tool have passed the real Docker/PMRepo suite.
import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"agentflow/internal/domain"
)

var ErrLFPToolDenied = errors.New("LFP_TOOL_DENIED")

// LFPToolAuthority must check the current database grant, connection and fence.
// Implementations must honor cancellation; an old cached admission is not valid.
type LFPToolAuthority interface {
	AuthorizeTool(context.Context, string) (domain.PMAdmission, error)
}

// LFPToolExecutor is a trusted transport, never a model-selected executable.
// A successful result means that all tool side effects are accounted for. A
// transport error (including cancellation) is ambiguous and freezes this router.
// Isolate must contain the whole process tree; it must not just kill a CLI client.
type LFPToolExecutor interface {
	Dispatch(context.Context, LFPToolBinding, LFPToolOperation) (LFPToolResult, error)
	Isolate(context.Context, LFPToolBinding) error
}

type LFPToolBinding struct {
	Admission domain.PMAdmission `json:"admission"`
	ThreadID  string             `json:"thread_id"`
	TurnID    string             `json:"turn_id"`
}

type LFPToolCall struct {
	CallID    string          `json:"callId"`
	ThreadID  string          `json:"threadId"`
	TurnID    string          `json:"turnId"`
	Namespace *string         `json:"namespace"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
}

type LFPToolOperation struct {
	CallID string `json:"call_id"`
	Tool   string `json:"tool"`
	// Only the controller supplies cwd, environment, container and admission.
	// Stdin can address only a session previously issued for this admission.
	RejectedArgumentsHash string `json:"rejected_arguments_hash,omitempty"`
	Command               string `json:"command"`
	SessionID             string `json:"session_id,omitempty"`
	Input                 string `json:"input,omitempty"`
	CloseStdin            bool   `json:"close_stdin,omitempty"`
	YieldMS               int    `json:"yield_ms"`
	TimeoutMS             int    `json:"timeout_ms,omitempty"`
}

type LFPToolResult struct {
	Output    string `json:"output"`
	ExitCode  int    `json:"exit_code"`
	SessionID string `json:"session_id,omitempty"`
	Running   bool   `json:"running"`
}

type lfpToolReceipt struct {
	Hash    string        `json:"hash"`
	State   string        `json:"state"`
	Failure string        `json:"failure,omitempty"`
	Result  LFPToolResult `json:"result"`
}

type LFPToolRouter struct {
	root                      string
	binding                   LFPToolBinding
	authority                 LFPToolAuthority
	executor                  LFPToolExecutor
	timeout                   time.Duration
	enforceRegisteredTimeouts bool
	longTestCommands          []string
}

// DispatchAppServer accepts only the experimental dynamic-tool server request.
// command/exec, thread/shellCommand and approval callbacks cannot enter this path.
// The transport owns request IDs and must not expose its app-server stdin to a task.
func (r *LFPToolRouter) DispatchAppServer(ctx context.Context, method string, params []byte) (LFPToolResult, error) {
	if method != "item/tool/call" || len(params) > 128<<10 {
		return LFPToolResult{}, ErrLFPToolDenied
	}
	var call LFPToolCall
	d := json.NewDecoder(bytes.NewReader(params))
	d.DisallowUnknownFields()
	if d.Decode(&call) != nil || d.Decode(new(any)) != io.EOF {
		return LFPToolResult{}, ErrLFPToolDenied
	}
	return r.Dispatch(ctx, call)
}

func NewLFPToolRouter(root string, binding LFPToolBinding, a LFPToolAuthority, e LFPToolExecutor, timeout time.Duration) (*LFPToolRouter, error) {
	if a == nil || e == nil || !filepath.IsAbs(root) || !lfpID.MatchString(binding.Admission.ID) || binding.Admission.State != "running" || binding.Admission.AuthRevision == 0 || binding.Admission.Generation == 0 || binding.ThreadID == "" || binding.TurnID == "" || timeout <= 0 || timeout > 30*time.Second {
		return nil, ErrLFPToolDenied
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(root)
	info, statErr := os.Stat(root)
	if err != nil || statErr != nil || real != filepath.Clean(root) || info.Mode().Perm()&0077 != 0 {
		return nil, ErrLFPToolDenied
	}
	return &LFPToolRouter{root: root, binding: binding, authority: a, executor: e, timeout: timeout}, nil
}

func toolHash(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func (r *LFPToolRouter) path(suffix string) string {
	return filepath.Join(r.root, r.binding.Admission.ID+suffix)
}

// fsync both the record and directory before an effect. Failure to persist a
// receipt is an unknown result; it never permits another dispatch.
func toolSave(path string, value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tool-intent-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (r *LFPToolRouter) lock(ctx context.Context) (func(), error) {
	f, err := os.OpenFile(r.path(".tool-lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for {
		if err = ctx.Err(); err != nil {
			f.Close()
			return nil, err
		}
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (r *LFPToolRouter) authorize(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	a, err := r.authority.AuthorizeTool(ctx, r.binding.Admission.ID)
	b := r.binding.Admission
	if err != nil || ctx.Err() != nil || a.ID != b.ID || a.ProjectID != b.ProjectID || a.IssueID != b.IssueID || a.SubjectID != b.SubjectID || a.ConnectionID != b.ConnectionID || a.AuthRevision != b.AuthRevision || a.Generation != b.Generation || a.State != "running" {
		return ErrLFPToolDenied
	}
	return nil
}

func (r *LFPToolRouter) validate(c LFPToolCall) (LFPToolOperation, error) {
	var op LFPToolOperation
	if c.ThreadID != r.binding.ThreadID || c.TurnID != r.binding.TurnID || c.CallID == "" || len(c.CallID) > 256 || (c.Namespace != nil && *c.Namespace != "") || len(c.Arguments) > 192<<10 {
		return op, ErrLFPToolDenied
	}
	decode := func(v any) bool {
		d := json.NewDecoder(bytes.NewReader(c.Arguments))
		d.DisallowUnknownFields()
		return d.Decode(v) == nil && d.Decode(new(any)) == io.EOF
	}
	op.CallID, op.Tool, op.YieldMS, op.TimeoutMS = c.CallID, c.Tool, 100, 30000
	switch c.Tool {
	case "meldloop_exec":
		var args struct {
			Command        string          `json:"command"`
			YieldMS        int             `json:"yield_ms"`
			TimeoutMS      int             `json:"timeout_ms"`
			MaxOutputChars json.RawMessage `json:"max_output_chars"`
		}
		if !decode(&args) || strings.TrimSpace(args.Command) == "" || len(args.Command) > 65536 || strings.ContainsRune(args.Command, 0) {
			return op, ErrLFPToolDenied
		}
		op.Command = args.Command
		if args.MaxOutputChars != nil {
			op.RejectedArgumentsHash = toolHash(c.Arguments)
		}
		if args.YieldMS != 0 {
			op.YieldMS = args.YieldMS
		}
		if args.TimeoutMS != 0 {
			op.TimeoutMS = args.TimeoutMS
		}
	case "meldloop_apply_patch":
		var args struct {
			Patch string `json:"patch"`
		}
		if !decode(&args) || !strings.HasPrefix(args.Patch, "diff --git ") || len(args.Patch) > 128<<10 || strings.ContainsRune(args.Patch, 0) {
			return op, ErrLFPToolDenied
		}
		op.Command = args.Patch
	case "meldloop_write_stdin":
		var args struct {
			SessionID string `json:"session_id"`
			Input     string `json:"input"`
			Close     bool   `json:"close_stdin"`
			YieldMS   int    `json:"yield_ms"`
		}
		if !decode(&args) || !lfpID.MatchString(args.SessionID) || len(args.Input) > 65536 {
			return op, ErrLFPToolDenied
		}
		op.SessionID, op.Input, op.CloseStdin = args.SessionID, args.Input, args.Close
		if args.YieldMS != 0 {
			op.YieldMS = args.YieldMS
		}
	default:
		return op, ErrLFPToolDenied
	}
	if op.YieldMS < 1 || op.YieldMS > 500 || op.TimeoutMS < 100 || op.TimeoutMS > 120000 {
		return op, ErrLFPToolDenied
	}
	if r.enforceRegisteredTimeouts && op.Tool == "meldloop_exec" && op.TimeoutMS > 30000 && !containsToolString(r.longTestCommands, op.Command) {
		return op, ErrLFPToolDenied
	}
	return op, nil
}

// Dispatch is serialized across controller processes. Persisted inflight state
// survives SIGKILL. Replays return a receipt only after current reauthorization;
// a changed payload or unknown predecessor cannot cause another side effect.
func (r *LFPToolRouter) Dispatch(parent context.Context, call LFPToolCall) (result LFPToolResult, err error) {
	op, err := r.validate(call)
	if err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(parent, r.timeout)
	defer cancel()
	unlock, err := r.lock(ctx)
	if err != nil {
		return result, err
	}
	defer unlock()
	if err = r.authorize(ctx); err != nil {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer stopCancel()
		_ = r.executor.Isolate(stopCtx, r.binding)
		return result, err
	}
	raw, _ := json.Marshal(struct {
		Binding   LFPToolBinding
		Operation LFPToolOperation
	}{r.binding, op})
	hash := toolHash(raw)
	// A provider may reuse a call ID in a later turn. The turn is part of the
	// receipt identity; within one turn a changed payload still freezes dispatch.
	receiptPath := r.path(".tool-" + toolHash(mustLFPJSON([]string{r.binding.ThreadID, r.binding.TurnID, op.CallID})) + ".json")
	statePath := r.path(".tool-state.json")
	var receipt lfpToolReceipt
	if data, readErr := os.ReadFile(statePath); readErr == nil {
		var state string
		if json.Unmarshal(data, &state) != nil || state != "idle" {
			return result, ErrLFPUnknown
		}
	} else if !os.IsNotExist(readErr) {
		return result, ErrLFPUnknown
	}
	if data, readErr := os.ReadFile(receiptPath); readErr == nil {
		if json.Unmarshal(data, &receipt) != nil || receipt.Hash != hash || receipt.State != "completed" {
			return result, ErrLFPUnknown
		}
		return receipt.Result, nil
	} else if !os.IsNotExist(readErr) {
		return result, ErrLFPUnknown
	}
	if err = toolSave(statePath, "inflight"); err != nil {
		return result, err
	}
	receipt = lfpToolReceipt{Hash: hash, State: "inflight"}
	if err = toolSave(receiptPath, receipt); err != nil {
		return result, ErrLFPUnknown
	}
	phase := "authorization"
	// Once intent is durable, any unexpected exit leaves this admission frozen.
	defer func() {
		if recover() != nil {
			err = ErrLFPUnknown
		}
		if err != nil {
			receipt.Failure = phase
			if ctx.Err() != nil {
				receipt.Failure += "_context_ended"
			}
			_ = toolSave(receiptPath, receipt)
			_ = toolSave(statePath, "unknown")
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer stopCancel()
			_ = r.executor.Isolate(stopCtx, r.binding)
			result = LFPToolResult{}
			err = ErrLFPUnknown
		}
	}()
	if err = r.authorize(ctx); err != nil {
		return result, err
	}
	phase = "dispatch"
	if op.RejectedArgumentsHash != "" {
		result = LFPToolResult{ExitCode: 2, Output: "Invalid argument max_output_chars. No command ran. Remove that field and submit a new meldloop_exec call. Supported fields: command, yield_ms, timeout_ms."}
	} else {
		result, err = r.executor.Dispatch(ctx, r.binding, op)
		if err != nil {
			return result, err
		}
	}
	if err = r.authorize(ctx); err != nil {
		return result, err
	}
	if len(result.Output) > 1<<20 {
		return LFPToolResult{}, ErrLFPUnknown
	}
	phase = "receipt"
	receipt.State, receipt.Result = "completed", result
	if err = toolSave(receiptPath, receipt); err != nil {
		return result, ErrLFPUnknown
	}
	if err = toolSave(statePath, "idle"); err != nil {
		return result, ErrLFPUnknown
	}
	return result, nil
}
