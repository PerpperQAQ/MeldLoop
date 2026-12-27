package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"agentflow/internal/domain"
)

const LFPTaskImage = "sha256:e4bf83874a3c27217bc32c1dce91038d093f83a0df7e8109ea1041efff9546d8"
const LFPPolicy = "lfp02-control-only-network-none-v1"

var lfpID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f-]{27}$`)
var ErrLFPUnsupported = errors.New("LFP_NATIVE_ENTRY_UNSUPPORTED")
var ErrLFPUnknown = errors.New("LFP_BOUNDARY_UNKNOWN")

type LFPAuthority interface {
	Admission(string) (domain.PMAdmission, error)
	AdmissionRecord(string) (domain.PMAdmission, error)
	TransitionAdmission(string, string, string, string) error
}
type LFPBoundaryConfig struct{ Root, Docker, Image, Policy string }
type LFPBoundary struct {
	config    LFPBoundaryConfig
	authority LFPAuthority
}
type LFPCapabilities struct {
	InternalCommand bool     `json:"internal_command"`
	Native          bool     `json:"native"`
	PolicyHash      string   `json:"policy_hash"`
	Disabled        []string `json:"disabled"`
}
type LFPCommandSpec struct {
	Argv       []string
	Entrypoint string
}
type LFPRecord struct {
	Admission       domain.PMAdmission `json:"admission"`
	Name            string             `json:"name"`
	ContainerID     string             `json:"container_id"`
	PolicyHash      string             `json:"policy_hash"`
	CommandHash     string             `json:"command_hash"`
	State           string             `json:"state"`
	IntentAt        time.Time          `json:"intent_at"`
	StartedAt       string             `json:"started_at"`
	FinishedAt      string             `json:"finished_at"`
	PID             int                `json:"pid"`
	ExitCode        int                `json:"exit_code"`
	StopRequestedAt time.Time          `json:"stop_requested_at,omitempty"`
	StoppedAt       time.Time          `json:"stopped_at,omitempty"`
	QuietUntil      time.Time          `json:"quiet_until,omitempty"`
	Checkpoint      map[string]string  `json:"checkpoint,omitempty"`
}
type lfpInspect struct {
	ID     string `json:"Id"`
	Image  string
	Config struct {
		Labels map[string]string
		User   string
	}
	State struct {
		Running               bool
		Pid, ExitCode         int
		StartedAt, FinishedAt string
	}
	HostConfig struct {
		NetworkMode    string
		ReadonlyRootfs bool
	}
}

func NewLFPBoundary(c LFPBoundaryConfig, a LFPAuthority) (*LFPBoundary, error) {
	if a == nil || c.Image != LFPTaskImage || c.Policy != LFPPolicy || !filepath.IsAbs(c.Root) || !filepath.IsAbs(c.Docker) {
		return nil, ErrLFPUnsupported
	}
	if e := os.MkdirAll(c.Root, 0700); e != nil {
		return nil, e
	}
	real, e := filepath.EvalSymlinks(c.Root)
	if e != nil || real != filepath.Clean(c.Root) {
		return nil, errors.New("boundary root must be canonical")
	}
	for _, n := range []string{"journal", "workspaces"} {
		if e = os.MkdirAll(filepath.Join(c.Root, n), 0700); e != nil {
			return nil, e
		}
	}
	return &LFPBoundary{c, a}, nil
}
func (b *LFPBoundary) Capabilities() LFPCapabilities {
	s := sha256.Sum256([]byte(b.config.Policy + "\n" + b.config.Image))
	return LFPCapabilities{true, false, hex.EncodeToString(s[:]), []string{"native-codex", "chat", "SOP", "worker", "MCP", "terminal", "browser", "schedule", "notification", "auxiliary-provider"}}
}
func (b *LFPBoundary) Workspace(id string) (string, error) {
	if !lfpID.MatchString(id) {
		return "", errors.New("invalid admission id")
	}
	return filepath.Join(b.config.Root, "workspaces", id), nil
}
func (b *LFPBoundary) journal(id string) string {
	return filepath.Join(b.config.Root, "journal", id+".json")
}
func (b *LFPBoundary) lock(id string) (func(), error) {
	if !lfpID.MatchString(id) {
		return nil, errors.New("invalid admission id")
	}
	f, e := os.OpenFile(b.journal(id)+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); e != nil {
		f.Close()
		return nil, e
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
}
func (b *LFPBoundary) save(r LFPRecord) error {
	data, e := json.MarshalIndent(r, "", "  ")
	if e != nil {
		return e
	}
	p := b.journal(r.Admission.ID)
	f, e := os.OpenFile(p+".tmp", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	_, e = f.Write(append(data, '\n'))
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e == nil {
		e = ce
	}
	if e != nil {
		return e
	}
	if e = os.Rename(p+".tmp", p); e != nil {
		return e
	}
	dir, e := os.Open(filepath.Dir(p))
	if e != nil {
		return e
	}
	defer dir.Close()
	return dir.Sync()
}
func (b *LFPBoundary) load(id string) (LFPRecord, error) {
	var r LFPRecord
	data, e := os.ReadFile(b.journal(id))
	if e == nil {
		e = json.Unmarshal(data, &r)
	}
	if e == nil && (r.Admission.ID != id || r.PolicyHash != b.Capabilities().PolicyHash) {
		e = ErrLFPUnknown
	}
	return r, e
}
func (b *LFPBoundary) docker(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, b.config.Docker, args...)
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + os.Getenv("HOME")}
	out, e := cmd.CombinedOutput()
	if e != nil {
		return out, fmt.Errorf("docker %s failed: %w", args[0], e)
	}
	return out, nil
}
func (b *LFPBoundary) rawInspect(ctx context.Context, r LFPRecord) (lfpInspect, error) {
	var data []lfpInspect
	out, e := b.docker(ctx, "inspect", r.Name)
	if e != nil {
		return lfpInspect{}, e
	}
	if json.Unmarshal(out, &data) != nil || len(data) != 1 {
		return lfpInspect{}, ErrLFPUnknown
	}
	v := data[0]
	if v.ID == "" || (r.ContainerID != "" && v.ID != r.ContainerID) || v.Image != b.config.Image || v.Config.Labels["ainative.lfv2.admission"] != r.Admission.ID || v.Config.Labels["ainative.lfv2.policy"] != r.PolicyHash || v.Config.User != "1000:1000" || v.HostConfig.NetworkMode != "none" || !v.HostConfig.ReadonlyRootfs {
		return v, ErrLFPUnknown
	}
	return v, nil
}
func (b *LFPBoundary) unknown(r *LFPRecord) {
	r.State = "unknown"
	_ = b.save(*r)
	if a, e := b.authority.AdmissionRecord(r.Admission.ID); e == nil {
		_ = b.authority.TransitionAdmission(a.ID, a.State, "unknown", "")
	}
}
func (b *LFPBoundary) Prepare(ctx context.Context, id string, spec LFPCommandSpec) (LFPRecord, error) {
	var r LFPRecord
	if spec.Entrypoint != "internal-command" || len(spec.Argv) == 0 || len(spec.Argv) > 64 {
		return r, ErrLFPUnsupported
	}
	unlock, e := b.lock(id)
	if e != nil {
		return r, e
	}
	defer unlock()
	if _, e = os.Stat(b.journal(id)); e == nil {
		return r, errors.New("existing intent: inspect before any retry")
	} else if !os.IsNotExist(e) {
		return r, e
	}
	a, e := b.authority.Admission(id)
	if e != nil {
		return r, e
	}
	if a.State != "queued" {
		return r, ErrLFPUnknown
	}
	image, e := b.docker(ctx, "image", "inspect", "--format", "{{.Id}}", b.config.Image)
	if e != nil || strings.TrimSpace(string(image)) != b.config.Image {
		return r, errors.New("fixed boundary image unavailable")
	}
	ws, _ := b.Workspace(id)
	if e = os.Mkdir(ws, 0777); e != nil {
		return r, e
	}
	if e = os.Chmod(ws, 0777); e != nil {
		return r, e
	}
	raw, _ := json.Marshal(spec.Argv)
	hash := sha256.Sum256(raw)
	r = LFPRecord{Admission: a, Name: "ainative-lfv2-lfp02-" + id, PolicyHash: b.Capabilities().PolicyHash, CommandHash: hex.EncodeToString(hash[:]), State: "create_intent", IntentAt: time.Now().UTC()}
	if e = b.save(r); e != nil {
		return r, e
	}
	args := []string{"create", "--name", r.Name, "--label", "ainative.lfv2.package=LFP-02", "--label", "ainative.lfv2.admission=" + id, "--label", "ainative.lfv2.policy=" + r.PolicyHash, "--network", "none", "--read-only", "--user", "1000:1000", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--pids-limit", "64", "--memory", "512m", "--cpus", "1", "--tmpfs", "/tmp:rw,nosuid,nodev,size=64m", "--tmpfs", "/home/node:rw,nosuid,nodev,size=64m,uid=1000,gid=1000", "--mount", "type=bind,src=" + ws + ",dst=/workspace", "--workdir", "/workspace", "--env", "HOME=/home/node", b.config.Image}
	args = append(args, spec.Argv...)
	out, e := b.docker(ctx, args...)
	if e != nil {
		b.unknown(&r)
		return r, ErrLFPUnknown
	}
	r.ContainerID = strings.TrimSpace(string(out))
	r.State = "prepared"
	if e = b.save(r); e != nil {
		b.unknown(&r)
		return r, e
	}
	if e = b.authority.TransitionAdmission(id, "queued", "prepared", ""); e != nil {
		b.unknown(&r)
		return r, e
	}
	return r, nil
}
func (b *LFPBoundary) Execute(ctx context.Context, id string) (LFPRecord, error) {
	unlock, e := b.lock(id)
	if e != nil {
		return LFPRecord{}, e
	}
	defer unlock()
	r, e := b.load(id)
	if e != nil {
		return r, e
	}
	if r.State != "prepared" {
		return r, ErrLFPUnknown
	}
	a, e := b.authority.Admission(id)
	if e != nil {
		return r, e
	}
	if a.Generation != r.Admission.Generation || a.AuthRevision != r.Admission.AuthRevision {
		return r, ErrLFPUnknown
	}
	if _, e = b.rawInspect(ctx, r); e != nil {
		b.unknown(&r)
		return r, e
	}
	// Close the database fence before starting; a revoke changes it to stop_requested.
	if e = b.authority.TransitionAdmission(id, "prepared", "running", ""); e != nil {
		return r, e
	}
	r.State = "start_intent"
	if e = b.save(r); e != nil {
		return r, e
	}
	if _, e = b.authority.Admission(id); e != nil {
		b.unknown(&r)
		return r, e
	}
	if _, e = b.docker(ctx, "start", r.Name); e != nil {
		b.unknown(&r)
		return r, ErrLFPUnknown
	}
	v, e := b.rawInspect(ctx, r)
	if e != nil {
		b.unknown(&r)
		return r, e
	}
	r.State = "running"
	r.PID = v.State.Pid
	r.StartedAt = v.State.StartedAt
	if e = b.save(r); e != nil {
		b.unknown(&r)
		return r, e
	}
	return r, nil
}
func (b *LFPBoundary) Inspect(ctx context.Context, id string) (LFPRecord, error) {
	unlock, e := b.lock(id)
	if e != nil {
		return LFPRecord{}, e
	}
	defer unlock()
	r, e := b.load(id)
	if e != nil {
		return r, e
	}
	v, e := b.rawInspect(ctx, r)
	if e != nil {
		b.unknown(&r)
		return r, ErrLFPUnknown
	}
	r.ContainerID = v.ID
	r.PID = v.State.Pid
	r.StartedAt = v.State.StartedAt
	r.FinishedAt = v.State.FinishedAt
	r.ExitCode = v.State.ExitCode
	if !v.State.Running && r.State != "terminated" {
		r.State = "exited_unverified"
	}
	e = b.save(r)
	return r, e
}
func (b *LFPBoundary) Checkpoint(id string) (map[string]string, error) {
	root, e := b.Workspace(id)
	if e != nil {
		return nil, e
	}
	result := map[string]string{}
	e = filepath.WalkDir(root, func(p string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		rel, _ := filepath.Rel(root, p)
		if d.IsDir() {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			target, e := os.Readlink(p)
			if e != nil {
				return e
			}
			result[rel] = "symlink:" + target
			return nil
		}
		if !d.Type().IsRegular() {
			result[rel] = "special:" + d.Type().String()
			return nil
		}
		info, e := d.Info()
		if e != nil {
			return e
		}
		if info.Size() > 16<<20 {
			return errors.New("checkpoint file exceeds candidate limit")
		}
		data, e := os.ReadFile(p)
		if e != nil {
			return e
		}
		h := sha256.Sum256(data)
		result[rel] = hex.EncodeToString(h[:])
		return nil
	})
	return result, e
}
func (b *LFPBoundary) Stop(ctx context.Context, id string) (LFPRecord, error) {
	unlock, e := b.lock(id)
	if e != nil {
		return LFPRecord{}, e
	}
	defer unlock()
	r, e := b.load(id)
	if e != nil {
		return r, e
	}
	if r.State == "terminated" {
		return r, nil
	}
	r.StopRequestedAt = time.Now().UTC()
	r.State = "stopping"
	if e = b.save(r); e != nil {
		return r, e
	}
	a, e := b.authority.AdmissionRecord(id)
	if e != nil {
		b.unknown(&r)
		return r, e
	}
	if a.State == "running" || a.State == "prepared" {
		if e = b.authority.TransitionAdmission(id, a.State, "stop_requested", ""); e != nil {
			b.unknown(&r)
			return r, e
		}
	}
	v, e := b.rawInspect(ctx, r)
	if e != nil {
		b.unknown(&r)
		return r, ErrLFPUnknown
	}
	if v.State.Running {
		if _, e = b.docker(ctx, "kill", "--signal", "KILL", r.Name); e != nil {
			b.unknown(&r)
			return r, ErrLFPUnknown
		}
	}
	v, e = b.rawInspect(ctx, r)
	if e != nil || v.State.Running || v.State.Pid != 0 {
		b.unknown(&r)
		return r, ErrLFPUnknown
	}
	r.ContainerID = v.ID
	r.StartedAt = v.State.StartedAt
	r.FinishedAt = v.State.FinishedAt
	r.ExitCode = v.State.ExitCode
	r.PID = 0
	r.StoppedAt = time.Now().UTC()
	first, e := b.Checkpoint(id)
	if e != nil {
		b.unknown(&r)
		return r, e
	}
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		b.unknown(&r)
		return r, ErrLFPUnknown
	case <-timer.C:
	}
	second, e := b.Checkpoint(id)
	if e != nil {
		b.unknown(&r)
		return r, e
	}
	left, _ := json.Marshal(first)
	right, _ := json.Marshal(second)
	v, e = b.rawInspect(ctx, r)
	if e != nil || v.State.Running || v.State.Pid != 0 || string(left) != string(right) {
		b.unknown(&r)
		return r, ErrLFPUnknown
	}
	r.State = "terminated"
	r.QuietUntil = time.Now().UTC()
	r.Checkpoint = second
	if e = b.save(r); e != nil {
		b.unknown(&r)
		return r, e
	}
	a, e = b.authority.AdmissionRecord(id)
	if e != nil {
		b.unknown(&r)
		return r, e
	}
	if e = b.authority.TransitionAdmission(id, a.State, "terminated", b.journal(id)); e != nil {
		b.unknown(&r)
		return r, e
	}
	return r, nil
}

// Watch is owned by the trusted controller. Loss of authority triggers stop;
// database/controller failure never authorizes another writer.
func (b *LFPBoundary) Watch(ctx context.Context, id string) error {
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			if _, e := b.authority.Admission(id); e != nil {
				stopCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				_, err := b.Stop(stopCtx, id)
				cancel()
				return err
			}
		}
	}
}
