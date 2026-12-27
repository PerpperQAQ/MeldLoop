package runtime

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

//go:embed lfp_assets/tool-supervisor.cjs
var lfpToolSupervisor []byte

const LFPToolDockerPolicy = "lfp02-uid1000-child-root-pid1-pipe-v1"

// Pinned policy digest of the original supervisor used in persisted journals.
const lfpOriginalToolPolicyHash = "9acea24a4a0a74ee9d9c68967d033737844e567edc419816fad9cf3003a8adf2"
const LFPToolImage = "sha256:3053dcaff4567d97b6ddb4f913570cd709ba29c439fb8d8b163851eab60683b4"

// Leave room for a bounded transactional grant lookup under host load while
// retaining time for process containment within the five-second target.
const lfpToolWatchAuthorityTimeout = time.Second

type LFPToolDockerConfig struct{ Root, Docker, Image string }
type LFPToolContainer struct {
	AdmissionID string `json:"admission_id"`
	CallHash    string `json:"call_hash"`
	SessionID   string `json:"session_id"`
	ContainerID string `json:"container_id"`
	Name        string `json:"name"`
	State       string `json:"state"`
	PolicyHash  string `json:"policy_hash"`
	Seq         int    `json:"seq"`
	Pending     bool   `json:"pending"`
	StartedAt   string `json:"started_at"`
	FinishedAt  string `json:"finished_at"`
	PID         int    `json:"pid"`
}
type toolMessage struct {
	Event    string `json:"event"`
	Seq      int    `json:"seq"`
	ExitCode int    `json:"exit_code"`
	Output   string `json:"output"`
	PID      int    `json:"pid"`
}
type toolLive struct {
	record   LFPToolContainer
	cmd      *exec.Cmd
	input    io.WriteCloser
	messages chan toolMessage
	// The scanner closes messages; the sole Wait goroutine closes done. Closed
	// channels broadcast completion to startup, dispatch and containment alike.
	done       chan struct{}
	scanned    chan struct{}
	waitErr    error // immutable after done closes
	cancel     context.CancelFunc
	output     io.ReadCloser
	diagnostic *lfpNativeDiagnostic
}

func (s *toolLive) release() {
	_ = s.input.Close()
	s.cancel()
	_ = s.output.Close()
}

type LFPToolDockerExecutor struct {
	mu                     sync.Mutex
	cancelMu               sync.Mutex
	activeID               string
	activeCancel           context.CancelFunc
	stopped                map[string]bool
	config                 LFPToolDockerConfig
	authority              LFPToolAuthority
	supervisor, policyHash string
	supervisorPaths        map[string]string
	live                   *toolLive
}

func NewLFPToolDockerExecutor(c LFPToolDockerConfig, a LFPToolAuthority) (*LFPToolDockerExecutor, error) {
	if a == nil || !filepath.IsAbs(c.Root) || !filepath.IsAbs(c.Docker) || c.Image != LFPToolImage {
		return nil, ErrLFPToolDenied
	}
	if e := os.MkdirAll(c.Root, 0700); e != nil {
		return nil, e
	}
	real, e := filepath.EvalSymlinks(c.Root)
	if e != nil || real != filepath.Clean(c.Root) {
		return nil, ErrLFPToolDenied
	}
	info, e := os.Stat(c.Root)
	if e != nil || info.Mode().Perm()&0077 != 0 {
		return nil, ErrLFPToolDenied
	}
	for _, dir := range []string{"journal", "workspaces"} {
		if e = os.MkdirAll(filepath.Join(c.Root, dir), 0700); e != nil {
			return nil, e
		}
	}
	p := filepath.Join(c.Root, "tool-supervisor.cjs")
	prefix := []byte(LFPToolDockerPolicy + "\n" + c.Image + "\n")
	policy := toolHash(append(prefix, lfpToolSupervisor...))
	paths := make(map[string]string)
	if data, err := os.ReadFile(p); err == nil && toolHash(append(prefix, data...)) == lfpOriginalToolPolicyHash {
		// An older container can still be mounted to this file. Its recovery
		// must verify the original digest, Docker label and exact mount path.
		paths[lfpOriginalToolPolicyHash] = p
		p = filepath.Join(c.Root, "tool-supervisor-recount.cjs")
	}
	if data, err := os.ReadFile(p); err == nil {
		if string(data) != string(lfpToolSupervisor) {
			return nil, ErrLFPToolDenied
		}
	} else if os.IsNotExist(err) {
		if err = os.WriteFile(p, lfpToolSupervisor, 0444); err != nil {
			return nil, err
		}
	} else {
		return nil, err
	}
	paths[policy] = p
	return &LFPToolDockerExecutor{config: c, authority: a, supervisor: p, stopped: map[string]bool{}, policyHash: policy, supervisorPaths: paths}, nil
}
func (e *LFPToolDockerExecutor) Workspace(id string) (string, error) {
	if !lfpID.MatchString(id) {
		return "", ErrLFPToolDenied
	}
	return filepath.Join(e.config.Root, "workspaces", id), nil
}
func (e *LFPToolDockerExecutor) path(id string) string {
	return filepath.Join(e.config.Root, "journal", id+".json")
}
func (e *LFPToolDockerExecutor) save(r LFPToolContainer) error {
	if r.SessionID != "" {
		if err := toolSave(filepath.Join(e.config.Root, "journal", r.AdmissionID+"-"+r.SessionID+".json"), r); err != nil {
			return err
		}
	}
	return toolSave(e.path(r.AdmissionID), r)
}
func (e *LFPToolDockerExecutor) command(ctx context.Context, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, e.config.Docker, args...)
	c.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + os.Getenv("HOME")}
	return c
}
func (e *LFPToolDockerExecutor) docker(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// These are daemon control/metadata commands, never task commands. Separate
	// stderr so inspect stdout and workspace/task content cannot enter diagnostics.
	diagnostic := newLFPNativeDiagnostic(e.config.Root, "tool-command-"+uuid.NewString())
	cmd := e.command(ctx, args...)
	cmd.Stderr = diagnostic
	b, err := cmd.Output()
	if err != nil {
		code := -1
		if cmd.ProcessState != nil {
			code = cmd.ProcessState.ExitCode()
		}
		diagnostic.event("daemon_command_failed", map[string]any{"operation": args[0], "exit_code": code, "error_class": lfpNativeErrorClass(err.Error())})
		return nil, fmt.Errorf("tool container %s failed", args[0])
	}
	return b, nil
}

// Inspect also validates the immutable configuration. It never accepts a mere name
// match as evidence that the same container/process has been contained.
func (e *LFPToolDockerExecutor) inspect(ctx context.Context, r *LFPToolContainer) (bool, error) {
	supervisor, known := e.supervisorPaths[r.PolicyHash]
	if !known {
		return false, ErrLFPUnknown
	}
	var xs []struct {
		ID     string `json:"Id"`
		Image  string
		Config struct {
			User            string
			Labels          map[string]string
			Cmd, Entrypoint []string
			WorkingDir      string
			OpenStdin       bool
		}
		HostConfig struct {
			NetworkMode      string
			ReadonlyRootfs   bool
			Privileged       bool
			CapAdd, CapDrop  []string
			SecurityOpt      []string
			Memory, NanoCpus int64
			PidsLimit        int64
		}
		Mounts []struct {
			Source, Destination string
			RW                  bool
		}
		State struct {
			Running               bool
			Pid                   int
			StartedAt, FinishedAt string
		}
	}
	b, err := e.docker(ctx, "inspect", r.ContainerID)
	if err != nil || json.Unmarshal(b, &xs) != nil || len(xs) != 1 {
		return false, ErrLFPUnknown
	}
	v := xs[0]
	if v.ID != r.ContainerID || v.Image != e.config.Image || v.Config.User != "0:0" || v.Config.Labels["ainative.lfv2.admission"] != r.AdmissionID || v.Config.Labels["ainative.lfv2.tool-policy"] != r.PolicyHash || v.HostConfig.NetworkMode != "none" || !v.HostConfig.ReadonlyRootfs || v.HostConfig.Privileged {
		return false, ErrLFPUnknown
	}
	if strings.Join(v.HostConfig.CapDrop, ",") != "ALL" || len(v.HostConfig.CapAdd) != 2 || !containsToolString(v.HostConfig.CapAdd, "SETUID") || !containsToolString(v.HostConfig.CapAdd, "SETGID") || !containsToolString(v.HostConfig.SecurityOpt, "no-new-privileges") {
		return false, ErrLFPUnknown
	}
	if strings.Join(v.Config.Cmd, "\n") != "node\n/supervisor.cjs" || strings.Join(v.Config.Entrypoint, "\n") != "docker-entrypoint.sh" || v.Config.WorkingDir != "/workspace" || !v.Config.OpenStdin || v.HostConfig.Memory != 512*1024*1024 || v.HostConfig.NanoCpus != 1000000000 || v.HostConfig.PidsLimit != 64 {
		return false, ErrLFPUnknown
	}
	ws, _ := e.Workspace(r.AdmissionID)
	if len(v.Mounts) != 2 {
		return false, ErrLFPUnknown
	}
	for _, m := range v.Mounts {
		if !((m.Source == ws && m.Destination == "/workspace" && m.RW) || (m.Source == supervisor && m.Destination == "/supervisor.cjs" && !m.RW)) {
			return false, ErrLFPUnknown
		}
	}
	r.StartedAt, r.FinishedAt, r.PID = v.State.StartedAt, v.State.FinishedAt, v.State.Pid
	return v.State.Running, nil
}
func containsToolString(xs []string, s string) bool {
	for _, x := range xs {
		if x == s || strings.TrimPrefix(x, "CAP_") == s {
			return true
		}
	}
	return false
}
func (e *LFPToolDockerExecutor) authorize(ctx context.Context, b LFPToolBinding) error {
	a, err := e.authority.AuthorizeTool(ctx, b.Admission.ID)
	p := b.Admission
	if err != nil || ctx.Err() != nil || a.State != "running" || a.ID != p.ID || a.Generation != p.Generation || a.AuthRevision != p.AuthRevision || a.SubjectID != p.SubjectID || a.ConnectionID != p.ConnectionID || a.ProjectID != p.ProjectID || a.IssueID != p.IssueID {
		return ErrLFPToolDenied
	}
	return nil
}
func (e *LFPToolDockerExecutor) start(ctx context.Context, b LFPToolBinding, op LFPToolOperation) (*toolLive, error) {
	begin := time.Now()
	id := b.Admission.ID
	if e.live != nil {
		return nil, ErrLFPUnknown
	}
	if data, err := os.ReadFile(e.path(id)); err == nil {
		var old LFPToolContainer
		if json.Unmarshal(data, &old) != nil || old.AdmissionID != id || old.State != "exited" || old.Pending {
			return nil, ErrLFPUnknown
		}
		if running, err := e.inspect(ctx, &old); err != nil || running {
			return nil, ErrLFPUnknown
		}
	} else if !os.IsNotExist(err) {
		return nil, ErrLFPUnknown
	}
	ws, err := e.Workspace(id)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(ws, 0777); err != nil {
		return nil, err
	}
	if err = os.Chmod(ws, 0777); err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(ws)
	if err != nil || real != ws {
		return nil, ErrLFPToolDenied
	}
	r := LFPToolContainer{AdmissionID: id, CallHash: toolHash([]byte(op.CallID)), SessionID: uuid.NewString(), State: "create_intent", PolicyHash: e.policyHash}
	diagnostic := newLFPNativeDiagnostic(e.config.Root, "tool-"+r.SessionID)
	diagnostic.started = begin
	diagnostic.event("workspace_prepared", nil)
	defer diagnostic.event("start_returned", nil)
	r.Name = "ainative-lfv2-lfp02-tool-" + r.SessionID
	if err = e.save(r); err != nil {
		return nil, err
	}
	args := []string{"create", "--interactive", "--name", r.Name, "--label", "ainative.lfv2.package=LFP-02", "--label", "ainative.lfv2.admission=" + id, "--label", "ainative.lfv2.tool-policy=" + e.policyHash, "--network", "none", "--read-only", "--user", "0:0", "--cap-drop", "ALL", "--cap-add", "SETUID", "--cap-add", "SETGID", "--security-opt", "no-new-privileges", "--pids-limit", "64", "--memory", "512m", "--cpus", "1", "--tmpfs", "/tmp:rw,nosuid,nodev,size=64m", "--tmpfs", "/home/node:rw,nosuid,nodev,size=64m,uid=1000,gid=1000", "--mount", "type=bind,src=" + ws + ",dst=/workspace", "--mount", "type=bind,src=" + e.supervisor + ",dst=/supervisor.cjs,readonly", "--workdir", "/workspace", e.config.Image, "node", "/supervisor.cjs"}
	diagnostic.event("create_requested", nil)
	data, err := e.docker(ctx, args...)
	diagnostic.event("create_returned", map[string]any{"failed": err != nil})
	if err != nil {
		return nil, ErrLFPUnknown
	}
	r.ContainerID = strings.TrimSpace(string(data))
	r.State = "start_intent"
	if err = e.save(r); err != nil {
		return nil, ErrLFPUnknown
	}
	if err = e.authorize(ctx, b); err != nil {
		return nil, err
	}
	diagnostic.event("start_authorized", nil)
	// A yielded command outlives one Dispatch context. Only containment owns the
	// CLI lifetime; cancelling an individual poll must not orphan the transport.
	life, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(life, e.config.Docker, "start", "--attach", "--interactive", r.ContainerID)
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + os.Getenv("HOME")}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		stdin.Close()
		return nil, err
	}
	cmd.Stderr = diagnostic
	s := &toolLive{record: r, cmd: cmd, input: stdin, output: stdout, cancel: cancel, diagnostic: diagnostic,
		messages: make(chan toolMessage, 16), done: make(chan struct{}), scanned: make(chan struct{})}
	e.live = s
	if err = cmd.Start(); err != nil {
		s.waitErr = err
		diagnostic.event("cli_spawn_failed", map[string]any{"error_class": lfpNativeErrorClass(err.Error())})
		close(s.messages)
		close(s.scanned)
		close(s.done)
		s.release()
		return nil, ErrLFPUnknown
	}
	diagnostic.event("cli_spawned", map[string]any{"pid": cmd.Process.Pid, "container_id": r.ContainerID})
	go func() {
		defer close(s.scanned)
		defer close(s.messages)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 4096), 2<<20)
		for scanner.Scan() {
			var m toolMessage
			if json.Unmarshal(scanner.Bytes(), &m) != nil {
				// Never copy stdout: it can contain task output after ready.
				diagnostic.event("protocol_invalid", nil)
				return
			}
			if m.Event == "ready" {
				diagnostic.event("supervisor_ready", nil)
			}
			select {
			case s.messages <- m:
			case <-life.Done():
				return
			}
		}
		if err := scanner.Err(); err != nil {
			diagnostic.event("stdout_error", map[string]any{"error_class": lfpNativeErrorClass(err.Error())})
		} else {
			diagnostic.event("stdout_eof", nil)
		}
	}()
	go func() {
		<-s.scanned // drain StdoutPipe before Wait closes it
		s.waitErr = cmd.Wait()
		code := cmd.ProcessState.ExitCode()
		diagnostic.event("cli_exit", map[string]any{"exit_code": code})
		close(s.done)
	}()
	select {
	case m, ok := <-s.messages:
		if !ok || m.Event != "ready" {
			return nil, ErrLFPUnknown
		}
	case <-s.done:
		return nil, ErrLFPUnknown
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if running, err := e.inspect(ctx, &s.record); err != nil || !running {
		return nil, ErrLFPUnknown
	}
	select {
	case <-s.scanned:
		return nil, ErrLFPUnknown
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	s.record.State = "running"
	if err = e.save(s.record); err != nil {
		return nil, err
	}
	return s, nil
}
func (e *LFPToolDockerExecutor) send(ctx context.Context, s *toolLive, p map[string]any) error {
	s.record.Seq++
	s.record.Pending = true
	p["seq"] = s.record.Seq
	if err := e.save(s.record); err != nil {
		return err
	}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { _, err := s.input.Write(append(data, '\n')); done <- err }()
	select {
	case err = <-done:
		return err
	case <-ctx.Done():
		s.input.Close()
		return ctx.Err()
	}
}

func (e *LFPToolDockerExecutor) Dispatch(ctx context.Context, b LFPToolBinding, op LFPToolOperation) (LFPToolResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var result LFPToolResult
	e.cancelMu.Lock()
	if e.stopped[b.Admission.ID] {
		e.cancelMu.Unlock()
		return result, ErrLFPToolDenied
	}
	ctx, cancel := context.WithCancel(ctx)
	e.activeID, e.activeCancel = b.Admission.ID, cancel
	e.cancelMu.Unlock()
	defer func() { cancel(); e.cancelMu.Lock(); e.activeID, e.activeCancel = "", nil; e.cancelMu.Unlock() }()
	if err := e.authorize(ctx, b); err != nil {
		return result, err
	}
	s := e.live
	if op.Tool == "meldloop_write_stdin" {
		if s == nil || s.record.AdmissionID != b.Admission.ID || s.record.SessionID != op.SessionID || s.record.State != "running" || s.record.Pending {
			return result, ErrLFPUnknown
		}
		action := "stdin"
		if op.Input == "" && !op.CloseStdin {
			action = "poll"
		}
		if err := e.send(ctx, s, map[string]any{"action": action, "text": op.Input, "close": op.CloseStdin}); err != nil && action != "poll" {
			return result, err
		}
		// A command may have exited and delivered its terminal message before a
		// read-only poll arrives. A closed input pipe does not invalidate that
		// receipt. Continue draining stdout and verify the exact stopped object.
		// Missing terminal evidence still times out to unknown; stdin writes never
		// use this exception because their delivery could be ambiguous.
	} else {
		if op.Tool != "meldloop_exec" && op.Tool != "meldloop_apply_patch" {
			return result, ErrLFPToolDenied
		}
		var err error
		s, err = e.start(ctx, b, op)
		if err != nil {
			return result, err
		}
		kind := "exec"
		if op.Tool == "meldloop_apply_patch" {
			kind = "patch"
		}
		if err = e.authorize(ctx, b); err != nil {
			return result, err
		}
		if err = e.send(ctx, s, map[string]any{"action": "start", "kind": kind, "command": op.Command, "timeout_ms": op.TimeoutMS}); err != nil {
			return result, err
		}
	}
	until := time.NewTimer(time.Duration(op.YieldMS) * time.Millisecond)
	defer until.Stop()
	ack := false
	for {
		select {
		case m, ok := <-s.messages:
			// A buffered terminal receipt is drained before channel closure. An
			// EOF without one is unknown, even when the CLI exited successfully.
			if !ok {
				return LFPToolResult{}, ErrLFPUnknown
			}
			if len(result.Output)+len(m.Output) > 1<<20 {
				return LFPToolResult{}, ErrLFPUnknown
			}
			result.Output += m.Output
			switch m.Event {
			case "started", "ack":
				if m.Seq != s.record.Seq {
					return result, ErrLFPUnknown
				}
				ack = true
				s.record.Pending = false
				if err := e.save(s.record); err != nil {
					return result, err
				}
			case "exited":
				result.ExitCode = m.ExitCode
				s.input.Close()
				select {
				case <-s.done:
				case <-ctx.Done():
					return LFPToolResult{}, ErrLFPUnknown
				}
				if running, err := e.inspect(ctx, &s.record); err != nil || running {
					return LFPToolResult{}, ErrLFPUnknown
				}
				s.record.State = "exited"
				s.record.Pending = false
				if err := e.save(s.record); err != nil {
					return LFPToolResult{}, err
				}
				e.live = nil
				s.release()
				return result, nil
			default:
				return LFPToolResult{}, ErrLFPUnknown
			}
		case <-until.C:
			if ack {
				result.Running = true
				result.SessionID = s.record.SessionID
				return result, nil
			}
			until.Reset(10 * time.Millisecond)
		case <-ctx.Done():
			return LFPToolResult{}, ctx.Err()
		}
	}
}

func (e *LFPToolDockerExecutor) Isolate(ctx context.Context, b LFPToolBinding) error {
	begin := time.Now()
	id := b.Admission.ID
	if !lfpID.MatchString(id) {
		return ErrLFPToolDenied
	}
	// Cancel an in-flight dispatch before waiting for its state lock. Otherwise a
	// blocked transport could postpone revocation until the dispatch timeout.
	e.cancelMu.Lock()
	e.stopped[id] = true
	if e.activeID == id && e.activeCancel != nil {
		e.activeCancel()
	}
	e.cancelMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	var r LFPToolContainer
	var diagnostic *lfpNativeDiagnostic
	phase := func(name string, extra map[string]any) {
		if diagnostic != nil {
			diagnostic.event(name, extra)
		}
	}
	if e.live != nil && e.live.record.AdmissionID == id {
		r = e.live.record
		d := e.live.diagnostic
		diagnostic = d
		d.event("contain_lock_acquired", map[string]any{"lock_wait_ms": time.Since(begin).Milliseconds()})
		defer d.event("contain_returned", nil)
		e.live.input.Close()
		d.event("lifeline_closed", nil)
		// Always release the local transport, including an unverifiable Docker
		// state. The durable journal still remains unknown on inspect failure.
		defer e.live.release()
	} else {
		data, err := os.ReadFile(e.path(id))
		if os.IsNotExist(err) {
			return e.save(LFPToolContainer{AdmissionID: id, PolicyHash: e.policyHash, State: "isolated_empty"})
		}
		if err != nil || json.Unmarshal(data, &r) != nil {
			return ErrLFPUnknown
		}
	}
	if r.AdmissionID != id || e.supervisorPaths[r.PolicyHash] == "" {
		return ErrLFPUnknown
	}
	if r.State == "isolated_empty" && r.ContainerID == "" {
		return nil
	}
	if r.State == "create_intent" && r.ContainerID == "" && lfpID.MatchString(r.SessionID) && r.Name == "ainative-lfv2-lfp02-tool-"+r.SessionID {
		// Creation may have succeeded immediately before the controller died.
		// Query the exact recorded name; daemon failure is not proof of absence.
		found, err := e.docker(ctx, "ps", "-a", "--no-trunc", "--filter", "name=^/"+r.Name+"$", "--format", "{{.ID}}")
		if err != nil {
			return ErrLFPUnknown
		}
		identity := strings.TrimSpace(string(found))
		if identity == "" {
			r.State = "isolated_empty"
			r.Pending = false
			return e.save(r)
		}
		if strings.Contains(identity, "\n") {
			return ErrLFPUnknown
		}
		r.ContainerID = identity
		if _, err = e.inspect(ctx, &r); err != nil {
			return err
		}
		if err = e.save(r); err != nil {
			return err
		}
	}
	if r.ContainerID == "" {
		return ErrLFPUnknown
	}
	phase("contain_inspect_requested", nil)
	running, err := e.inspect(ctx, &r)
	phase("contain_inspect_returned", map[string]any{"running": running, "failed": err != nil})
	if err != nil {
		return err
	}
	if running {
		// Close the lifeline first, then kill only the exact validated identity.
		// Repeated inspect polling adds unbounded daemon round trips before kill.
		// A failed kill can race with natural exit; only the final inspect decides.
		phase("contain_kill_requested", nil)
		_, killErr := e.docker(ctx, "kill", "--signal", "KILL", r.ContainerID)
		phase("contain_kill_returned", map[string]any{"failed": killErr != nil})
		if running, err = e.inspect(ctx, &r); err != nil || running {
			return ErrLFPUnknown
		}
	}
	phase("contain_stopped_verified", nil)
	r.State = "isolated"
	r.Pending = false
	e.live = nil
	return e.save(r)
}

// Watch is supplementary in-flight revocation handling. Admission at every call
// and the pipe/UID boundary remain mandatory; a polling loop alone is insufficient.
func (e *LFPToolDockerExecutor) Watch(ctx context.Context, b LFPToolBinding) error {
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			return errors.Join(ctx.Err(), e.Isolate(stop, b))
		case <-t.C:
			check, cancel := context.WithTimeout(ctx, lfpToolWatchAuthorityTimeout)
			err := e.authorize(check, b)
			checkErr := check.Err()
			cancel()
			if err != nil {
				stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				return errors.Join(err, checkErr, e.Isolate(stop, b))
			}
		}
	}
}
