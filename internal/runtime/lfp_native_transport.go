package runtime

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/base64"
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
)

//go:embed lfp_assets/model-supervisor.cjs
var lfpModelSupervisor []byte

//go:embed lfp_assets/model-config.toml
var lfpModelConfig []byte

const LFPModelPolicy = "lfp02-model-pipe-provider-v1"

type LFPModelObject struct {
	Name        string `json:"name"`
	ID          string `json:"id"`
	AdmissionID string `json:"admission_id"`
	Home        string `json:"home"`
	PolicyHash  string `json:"policy_hash"`
	State       string `json:"state"`
	StartedAt   string `json:"started_at"`
	FinishedAt  string `json:"finished_at"`
	PID         int    `json:"pid"`
}
type LFPProviderReply struct {
	Status      int
	ContentType string
	Body        []byte
}
type LFPProviderForward func(context.Context, []byte) (LFPProviderReply, error)
type LFPModelTransport struct {
	root, docker string
	policy       string
}
type lfpModelFrame struct {
	Kind    string          `json:"kind"`
	ID      string          `json:"id"`
	Body    string          `json:"body"`
	Message json.RawMessage `json:"message"`
}
type lfpRPC struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}
type lfpModelLive struct {
	object   LFPModelObject
	input    io.WriteCloser
	messages chan lfpRPC
	done     chan struct{}
	writeMu  sync.Mutex
	seq      int
	cancel   context.CancelFunc
}

func NewLFPModelTransport(root, docker string) (*LFPModelTransport, error) {
	if !filepath.IsAbs(root) || !filepath.IsAbs(docker) {
		return nil, ErrLFPToolDenied
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(root)
	fi, se := os.Stat(root)
	if err != nil || se != nil || real != filepath.Clean(root) || fi.Mode().Perm()&0077 != 0 {
		return nil, ErrLFPToolDenied
	}
	for name, data := range map[string][]byte{"model-supervisor.cjs": lfpModelSupervisor, "model-config.toml": lfpModelConfig} {
		path := filepath.Join(root, name)
		old, e := os.ReadFile(path)
		if e == nil {
			if string(old) != string(data) {
				return nil, ErrLFPToolDenied
			}
		} else if os.IsNotExist(e) {
			if e = os.WriteFile(path, data, 0444); e != nil {
				return nil, e
			}
		} else {
			return nil, e
		}
	}
	return &LFPModelTransport{root: root, docker: docker, policy: toolHash(append(append([]byte(LFPModelPolicy+LFPTaskImage), lfpModelSupervisor...), lfpModelConfig...))}, nil
}
func (t *LFPModelTransport) command(ctx context.Context, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, t.docker, args...)
	c.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + os.Getenv("HOME")}
	return c
}
func (t *LFPModelTransport) dockerCall(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	b, e := t.command(ctx, args...).CombinedOutput()
	if e != nil {
		return nil, errors.New("MODEL_CONTAINER_UNAVAILABLE")
	}
	return b, nil
}
func (t *LFPModelTransport) Intent(admission, home string) (LFPModelObject, error) {
	if !lfpID.MatchString(admission) || !filepath.IsAbs(home) {
		return LFPModelObject{}, ErrLFPToolDenied
	}
	real, e := filepath.EvalSymlinks(home)
	if e != nil || real != home {
		return LFPModelObject{}, ErrLFPToolDenied
	}
	return LFPModelObject{Name: "ainative-lfv2-lfp02-model-" + admission, AdmissionID: admission, Home: home, PolicyHash: t.policy, State: "intent"}, nil
}
func (t *LFPModelTransport) create(ctx context.Context, r *LFPModelObject) error {
	if r.State != "intent" || r.PolicyHash != t.policy {
		return ErrLFPUnknown
	}
	// Materialize the nested file mount's destination on the host before runc
	// resolves the parent bind. On Desktop/VirtioFS, creating this placeholder
	// during container init can fail after create succeeded but before start.
	// This does not retry a failed start or weaken the read-only config mount.
	if e := prepareLFPConfigMount(r.Home); e != nil {
		return e
	}
	args := []string{"create", "-i", "--name", r.Name, "--label", "ainative.lfv2.package=LFP-02", "--label", "ainative.lfv2.admission=" + r.AdmissionID, "--label", "ainative.lfv2.model-policy=" + t.policy, "--network", "none", "--read-only", "--user", "1000:1000", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--pids-limit", "64", "--memory", "512m", "--cpus", "1", "--workdir", "/workspace", "--tmpfs", "/tmp:rw,nosuid,nodev,size=64m", "--tmpfs", "/home/node:rw,nosuid,nodev,size=64m,uid=1000,gid=1000", "--tmpfs", "/workspace:rw,nosuid,nodev,size=16m,uid=1000,gid=1000", "--env", "HOME=/home/node", "--env", "CODEX_HOME=/state", "--mount", "type=bind,src=" + r.Home + ",dst=/state", "--mount", "type=bind,src=" + filepath.Join(t.root, "model-config.toml") + ",dst=/state/config.toml,readonly", "--mount", "type=bind,src=" + filepath.Join(t.root, "model-supervisor.cjs") + ",dst=/supervisor.cjs,readonly", LFPTaskImage, "node", "/supervisor.cjs"}
	b, e := t.dockerCall(ctx, args...)
	if e != nil {
		return e
	}
	r.ID = strings.TrimSpace(string(b))
	r.State = "created"
	return nil
}

func prepareLFPConfigMount(home string) error {
	path := filepath.Join(home, "config.toml")
	// Match runc's ordinary placeholder mode: only the container overlay is
	// read-only. The host must be able to reconcile a retained checkpoint again.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if os.IsExist(err) {
		info, statErr := os.Lstat(path)
		if statErr != nil || !info.Mode().IsRegular() {
			return ErrLFPToolDenied
		}
		// A checkpoint may already contain runc's empty destination file.
		return nil
	}
	if err != nil {
		return err
	}
	err = f.Sync()
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	dir, err := os.Open(home)
	if err != nil {
		return err
	}
	err = dir.Sync()
	_ = dir.Close()
	return err
}

// Inspect adopts an intent by its unguessable name only after validating every
// security-relevant immutable field; a different object is never stopped/reused.
func (t *LFPModelTransport) Inspect(ctx context.Context, r *LFPModelObject) (bool, error) {
	if r.PolicyHash != t.policy || !lfpID.MatchString(r.AdmissionID) || r.Name != "ainative-lfv2-lfp02-model-"+r.AdmissionID {
		return false, ErrLFPUnknown
	}
	target := r.ID
	if target == "" {
		target = r.Name
	}
	b, e := t.dockerCall(ctx, "inspect", target)
	if e != nil {
		return false, ErrLFPUnknown
	}
	var rows []struct {
		ID     string `json:"Id"`
		Image  string
		Config struct {
			User, WorkingDir string
			Cmd, Entrypoint  []string
			Labels           map[string]string
			Env              []string
			OpenStdin        bool
		}
		HostConfig struct {
			NetworkMode                  string
			ReadonlyRootfs, Privileged   bool
			CapAdd, CapDrop, SecurityOpt []string
			Memory, NanoCpus, PidsLimit  int64
			Tmpfs                        map[string]string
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
	if json.Unmarshal(b, &rows) != nil || len(rows) != 1 {
		return false, ErrLFPUnknown
	}
	v := rows[0]
	if (r.ID != "" && v.ID != r.ID) || v.Image != LFPTaskImage || v.Config.User != "1000:1000" || v.Config.Labels["ainative.lfv2.admission"] != r.AdmissionID || v.Config.Labels["ainative.lfv2.model-policy"] != t.policy || v.HostConfig.NetworkMode != "none" || !v.HostConfig.ReadonlyRootfs || v.HostConfig.Privileged || len(v.HostConfig.CapAdd) != 0 || strings.Join(v.HostConfig.CapDrop, ",") != "ALL" || !containsToolString(v.HostConfig.SecurityOpt, "no-new-privileges") || v.HostConfig.Memory != 512<<20 || v.HostConfig.NanoCpus != 1000000000 || v.HostConfig.PidsLimit != 64 || v.Config.WorkingDir != "/workspace" || !v.Config.OpenStdin || strings.Join(v.Config.Cmd, "\n") != "node\n/supervisor.cjs" || strings.Join(v.Config.Entrypoint, "\n") != "docker-entrypoint.sh" {
		return false, ErrLFPUnknown
	}
	expected := map[string]struct {
		source string
		rw     bool
	}{"/state": {r.Home, true}, "/state/config.toml": {filepath.Join(t.root, "model-config.toml"), false}, "/supervisor.cjs": {filepath.Join(t.root, "model-supervisor.cjs"), false}}
	if len(v.Mounts) != len(expected) {
		return false, ErrLFPUnknown
	}
	for _, m := range v.Mounts {
		x, ok := expected[m.Destination]
		if !ok || x.source != m.Source || x.rw != m.RW {
			return false, ErrLFPUnknown
		}
	}
	if len(v.HostConfig.Tmpfs) != 3 || v.HostConfig.Tmpfs["/workspace"] != "rw,nosuid,nodev,size=16m,uid=1000,gid=1000" || v.HostConfig.Tmpfs["/tmp"] != "rw,nosuid,nodev,size=64m" || v.HostConfig.Tmpfs["/home/node"] != "rw,nosuid,nodev,size=64m,uid=1000,gid=1000" {
		return false, ErrLFPUnknown
	}
	r.ID = v.ID
	r.PID = v.State.Pid
	r.StartedAt = v.State.StartedAt
	r.FinishedAt = v.State.FinishedAt
	if v.State.Running {
		r.State = "running"
	} else {
		r.State = "stopped"
	}
	return v.State.Running, nil
}
func (t *LFPModelTransport) start(parent context.Context, r LFPModelObject, forward LFPProviderForward) (*lfpModelLive, error) {
	if r.ID == "" {
		return nil, ErrLFPUnknown
	}
	ctx, cancel := context.WithCancel(parent)
	diagnostic := newLFPNativeDiagnostic(t.root, r.AdmissionID)
	diagnostic.event("cli_prepare", nil)
	cmd := t.command(ctx, "start", "-a", "-i", r.ID)
	input, e := cmd.StdinPipe()
	if e != nil {
		_, _ = diagnostic.Write([]byte(e.Error()))
		diagnostic.event("cli_stdin_pipe_failed", nil)
		cancel()
		return nil, e
	}
	output, e := cmd.StdoutPipe()
	if e != nil {
		_ = input.Close()
		_, _ = diagnostic.Write([]byte(e.Error()))
		diagnostic.event("cli_stdout_pipe_failed", nil)
		cancel()
		return nil, e
	}
	// Only bounded pre-ready stderr is retained, in private controller storage.
	// Never copy CLI diagnostics into public server logs or execution responses.
	cmd.Stderr = diagnostic
	if e = cmd.Start(); e != nil {
		_, _ = diagnostic.Write([]byte(e.Error()))
		diagnostic.event("cli_spawn_failed", map[string]any{"error_class": lfpNativeErrorClass(e.Error())})
		cancel()
		return nil, e
	}
	diagnostic.event("cli_spawned", map[string]any{"cli_pid": cmd.Process.Pid})
	s := &lfpModelLive{object: r, input: input, messages: make(chan lfpRPC, 128), done: make(chan struct{}), cancel: cancel}
	scanned := make(chan struct{})
	go func() {
		defer close(scanned)
		defer close(s.messages)
		defer input.Close()
		scan := bufio.NewScanner(output)
		scan.Buffer(make([]byte, 4096), 16<<20)
		for scan.Scan() {
			var f lfpModelFrame
			if json.Unmarshal(scan.Bytes(), &f) != nil {
				break
			}
			switch f.Kind {
			case "ready":
				diagnostic.event("supervisor_ready", nil)
			case "rpc":
				var m lfpRPC
				if json.Unmarshal(f.Message, &m) != nil {
					return
				}
				select {
				case s.messages <- m:
				case <-ctx.Done():
					return
				}
			case "provider":
				raw, err := base64.StdEncoding.DecodeString(f.Body)
				if err != nil || len(raw) > 4<<20 {
					return
				}
				reply, err := forward(ctx, raw)
				if err != nil {
					reply = LFPProviderReply{Status: 403, ContentType: "application/json", Body: []byte(`{"error":{"message":"provider request denied"}}`)}
				}
				if s.write(map[string]any{"kind": "provider", "id": f.ID, "status": reply.Status, "content_type": reply.ContentType, "body": base64.StdEncoding.EncodeToString(reply.Body)}) != nil {
					return
				}
			default:
				return
			}
		}
		diagnostic.event("stdout_finished", map[string]any{"scanner_error": scan.Err() != nil})
	}()
	// Drain stdout before Wait closes the pipe; terminal messages are evidence.
	go func() {
		<-scanned
		err := cmd.Wait()
		extra := map[string]any{"context_canceled": ctx.Err() != nil}
		if cmd.ProcessState != nil {
			extra["exit_code"] = cmd.ProcessState.ExitCode()
		}
		if err != nil {
			extra["exit_error_type"] = fmt.Sprintf("%T", err)
		}
		diagnostic.event("cli_wait", extra)
		close(s.done)
	}()
	return s, nil
}
func (s *lfpModelLive) write(value any) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return json.NewEncoder(s.input).Encode(value)
}
func (s *lfpModelLive) rpc(ctx context.Context, method string, params any) (json.RawMessage, error) {
	s.seq++
	id := s.seq
	if e := s.write(map[string]any{"kind": "rpc", "message": map[string]any{"id": id, "method": method, "params": params}}); e != nil {
		return nil, e
	}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case m, ok := <-s.messages:
			if !ok {
				return nil, ErrLFPUnknown
			}
			if string(m.ID) == fmt.Sprint(id) && m.Method == "" {
				if len(m.Error) > 0 {
					return nil, errors.New("NATIVE_RPC_REJECTED")
				}
				return m.Result, nil
			}
			// Before turn/start returns no model-selected request is admissible.
			if m.Method != "" && len(m.ID) > 0 {
				if e := s.reject(m.ID); e != nil {
					return nil, e
				}
			}
		}
	}
}
func (s *lfpModelLive) reject(id json.RawMessage) error {
	return s.write(map[string]any{"kind": "rpc", "message": map[string]any{"id": id, "error": map[string]any{"code": -32601, "message": "unsupported controller request"}}})
}
func (t *LFPModelTransport) Contain(ctx context.Context, r *LFPModelObject, live *lfpModelLive) error {
	if live != nil {
		_ = live.input.Close()
	}
	if r.ID == "" && (r.State == "intent" || r.State == "absent_verified") {
		// A failed create is resolved only by a successful daemon query showing no
		// exact-name object. Connection failure is never evidence of absence.
		b, e := t.dockerCall(ctx, "ps", "-a", "--filter", "name=^/"+r.Name+"$", "--format", "{{.ID}}")
		if e != nil {
			return ErrLFPUnknown
		}
		if strings.TrimSpace(string(b)) == "" {
			r.State = "absent_verified"
			return nil
		}
	}
	for i := 0; i < 20; i++ {
		running, e := t.Inspect(ctx, r)
		if e != nil {
			return e
		}
		if !running {
			if live != nil {
				live.cancel()
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	if _, e := t.dockerCall(ctx, "kill", "--signal", "KILL", r.ID); e != nil {
		return ErrLFPUnknown
	}
	running, e := t.Inspect(ctx, r)
	if e != nil || running {
		return ErrLFPUnknown
	}
	if live != nil {
		live.cancel()
	}
	return nil
}

func lfpDynamicTools() []map[string]any {
	specs := []struct {
		name     string
		props    map[string]any
		required []string
	}{
		{"meldloop_exec", map[string]any{"command": map[string]string{"type": "string"}, "yield_ms": map[string]string{"type": "integer"}, "timeout_ms": map[string]string{"type": "integer"}}, []string{"command"}},
		{"meldloop_apply_patch", map[string]any{"patch": map[string]string{"type": "string"}}, []string{"patch"}},
		{"meldloop_write_stdin", map[string]any{"session_id": map[string]string{"type": "string"}, "input": map[string]string{"type": "string"}, "close_stdin": map[string]string{"type": "boolean"}, "yield_ms": map[string]string{"type": "integer"}}, []string{"session_id", "input"}}}
	out := []map[string]any{}
	for _, x := range specs {
		if _, ok := x.props["yield_ms"]; ok {
			x.props["yield_ms"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 500, "description": "Wait 1–500 ms; if session_id is returned, poll that same session with meldloop_write_stdin and empty input."}
		}
		if _, ok := x.props["timeout_ms"]; ok {
			x.props["timeout_ms"] = map[string]any{"type": "integer", "minimum": 100, "maximum": 120000, "description": "Default 30000 ms; above 30000 is allowed only for an operator-registered test command. Polling never extends the deadline."}
		}
		description := map[string]string{
			"meldloop_exec":        "Run a shell command in this task's persistent isolated workspace. Use find or grep to discover files and Node.js for scripting. The task image has git and sh, but no rg or python3. Chain dependent commands with && so the first failure remains visible. Returns stdout, stderr, exit_code or session_id; poll an unfinished session instead of duplicating a command.",
			"meldloop_apply_patch": "Apply a standard unified diff in the task workspace (diff --git, ---, +++, @@). This tool does not accept Begin Patch syntax. Only relative workspace paths are allowed.",
			"meldloop_write_stdin": "Send input to or poll the exact session_id returned by this task's meldloop_exec. Use empty input to poll. close_stdin sends EOF. A returned exit_code is terminal.",
		}[x.name]
		out = append(out, map[string]any{"name": x.name, "description": description, "inputSchema": map[string]any{"type": "object", "properties": x.props, "required": x.required, "additionalProperties": false}})
	}
	return out
}
