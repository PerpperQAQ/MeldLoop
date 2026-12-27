package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLFP02NativeDiagnostics(t *testing.T) {
	d := newLFPNativeDiagnostic(t.TempDir(), "fixture")
	_, _ = d.Write([]byte("Cannot connect to the Docker daemon\n" + strings.Repeat("x", 8192)))
	d.event("cli_spawned", nil)
	d.event("supervisor_ready", nil)
	_, _ = d.Write([]byte("TASK-CONTENT-AND-PROVIDER-SECRET-MUST-NOT-BE-RETAINED"))
	d.event("cli_wait", map[string]any{"exit_code": 1})
	b, err := os.ReadFile(d.path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(d.path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("startup diagnostic must stay private")
	}
	if len(d.prefix) != 4096 || strings.Contains(string(b), "TASK-CONTENT-AND-PROVIDER-SECRET") || !strings.Contains(string(b), "daemon_unavailable") {
		t.Fatal("startup stderr retention boundary violated")
	}
	if lfpNativeErrorClass("unexpected sensitive payload") != "unclassified_private_detail" {
		t.Fatal("unrecognized errors must not become public codes")
	}
	t.Run("cli_exit_before_ready", func(t *testing.T) {
		root := t.TempDir()
		command := filepath.Join(root, "docker-failure")
		if err := os.WriteFile(command, []byte("#!/bin/sh\nprintf 'Error response from daemon: fixture mount failed\\n' >&2\nexit 1\n"), 0700); err != nil {
			t.Fatal(err)
		}
		transport := &LFPModelTransport{root: root, docker: command}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		live, err := transport.start(ctx, LFPModelObject{ID: "fixture", AdmissionID: "fixture"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-live.done:
		case <-ctx.Done():
			t.Fatal("failed CLI did not finish")
		}
		b, err := os.ReadFile(filepath.Join(root, "diagnostics/fixture.jsonl"))
		if err != nil || !strings.Contains(string(b), `"exit_code":1`) || !strings.Contains(string(b), "daemon_rejected") || strings.Contains(string(b), `"supervisor_ready":true`) {
			t.Fatal("pre-ready CLI failure lost its exit receipt", err)
		}
	})
}
