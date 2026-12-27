package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Only pre-ready stderr is retained, under the trusted 0700 controller root.
// The supervisor emits ready before receiving task prompts or provider traffic.
// Nothing from stdout, RPC frames, prompts, credentials or post-ready stderr is
// copied into diagnostics. These private files are never returned by the API.
type lfpNativeDiagnostic struct {
	mu      sync.Mutex
	path    string
	started time.Time
	ready   bool
	prefix  []byte
	total   int
}

func newLFPNativeDiagnostic(root, admission string) *lfpNativeDiagnostic {
	dir := filepath.Join(root, "diagnostics")
	_ = os.MkdirAll(dir, 0700)
	return &lfpNativeDiagnostic{path: filepath.Join(dir, admission+".jsonl"), started: time.Now()}
}

func (d *lfpNativeDiagnostic) Write(b []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.ready {
		d.total += len(b)
		if n := 4096 - len(d.prefix); n > 0 {
			if n > len(b) {
				n = len(b)
			}
			d.prefix = append(d.prefix, b[:n]...)
		}
	}
	return len(b), nil
}

func (d *lfpNativeDiagnostic) event(phase string, extra map[string]any) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if phase == "supervisor_ready" {
		d.ready = true
	}
	row := map[string]any{"at": time.Now().UTC(), "phase": phase, "elapsed_ms": time.Since(d.started).Milliseconds(), "supervisor_ready": d.ready, "startup_stderr_bytes": d.total, "startup_stderr_sha256": toolHash(d.prefix), "startup_stderr_class": lfpNativeErrorClass(string(d.prefix))}
	// Raw startup diagnostics stay private; public evidence uses only the class,
	// byte count and hash. The bounded prefix cannot grow with task execution.
	if len(d.prefix) != 0 {
		row["private_startup_stderr"] = string(d.prefix)
	}
	for key, value := range extra {
		row[key] = value
	}
	b, err := json.Marshal(row)
	if err != nil {
		return
	}
	f, err := os.OpenFile(d.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err == nil {
		_, _ = f.Write(append(b, '\n'))
		_ = f.Close()
	}
}

func lfpNativeErrorClass(text string) string {
	lower := strings.ToLower(text)
	for _, item := range []struct{ text, class string }{
		{"cannot connect to the docker daemon", "daemon_unavailable"},
		{"error during connect", "daemon_connect_error"},
		{"too many open files", "file_descriptor_limit"},
		{"resource temporarily unavailable", "resource_unavailable"},
		{"cannot allocate memory", "memory_unavailable"},
		{"permission denied", "permission_denied"},
		{"no such file or directory", "file_unavailable"},
		{"error response from daemon", "daemon_rejected"},
		{"context canceled", "context_canceled"},
		{"context deadline exceeded", "context_deadline"},
		{"connection reset", "connection_reset"},
		{"eof", "unexpected_eof"},
	} {
		if strings.Contains(lower, item.text) {
			return item.class
		}
	}
	if text == "" {
		return "empty"
	}
	return "unclassified_private_detail"
}
