package runtime

import (
	"agentflow/internal/domain"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

type lfpForwardAuthority struct {
	lfpTurnAuthority
	conn domain.PMConnection
}

func (a lfpForwardAuthority) ResolveConnection(string, string, string, string) (domain.PMConnection, error) {
	return a.conn, nil
}
func lfpForwardFixture(t *testing.T, handler http.HandlerFunc) (*LFPExecutionService, *lfpExecutionLive, *atomic.Int32) {
	t.Helper()
	batch, scope := lfpBatchFixture(t)
	root := t.TempDir()
	os.Mkdir(filepath.Join(root, "records"), 0700)
	key := filepath.Join(root, "key")
	os.WriteFile(key, []byte("synthetic-forward-only"), 0600)
	calls := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); handler(w, r) }))
	t.Cleanup(server.Close)
	a := domain.PMAdmission{ID: "admission", SubjectID: scope.SubjectID, ProjectID: scope.ProjectID, IssueID: scope.IssueID, ConnectionID: scope.ConnectionID}
	deadline := time.Now().Add(time.Minute)
	round, e := batch.ReserveRound("executor", "fixture-round", scope, deadline)
	if e != nil {
		t.Fatal(e)
	}
	l := &lfpExecutionLive{record: LFPExecutionRecord{Admission: a, Turns: []LFPExecutionTurn{{State: "inflight", DeadlineAt: deadline, BatchRoundID: round}}}}
	s := &LFPExecutionService{config: LFPExecutionConfig{Root: root, AllowedProjects: []string{a.ProjectID}, AllowedSubjects: []string{a.SubjectID}, Providers: map[string]LFPProviderConfig{scope.CredentialRef: {URL: server.URL + "/v1/responses", KeyFile: key, Model: scope.Model, MaxRequests: 64}}}, authority: lfpForwardAuthority{lfpTurnAuthority: lfpTurnAuthority{admission: a}, conn: domain.PMConnection{CredentialRef: scope.CredentialRef}}, batch: batch}
	return s, l, calls
}

var lfpForwardBody = []byte(`{"model":"test-model","tools":[]}`)

func TestLFP03ForwardOptionalToolList(t *testing.T) {
	for _, tc := range []struct {
		name, extra string
		allow       bool
	}{
		{"omitted", "", true}, {"empty", `,"tools":[]`, true},
		{"registered", `,"tools":[{"type":"function","name":"meldloop_exec"}]`, true},
		{"null", `,"tools":null`, false}, {"object", `,"tools":{}`, false},
		{"builtin", `,"tools":[{"type":"function","name":"exec_command"}]`, false},
		{"server_tool", `,"tools":[{"type":"web_search"}]`, false},
		{"nested", `,"tools":[{"type":"namespace","name":"functions","tools":[{"type":"function","name":"exec_command"}]}]`, false},
		{"empty_explicit_with_manifest", `,"tools":[],"input":[{"type":"additional_tools","role":"developer","tools":[]}]`, true},
		{"forbidden_explicit_with_manifest", `,"tools":[{"type":"custom","name":"exec"}],"input":[{"type":"additional_tools","role":"developer","tools":[]}]`, false},
		{"user_manifest", `,"input":[{"type":"additional_tools","role":"user","tools":[]}]`, false},
		{"background", `,"background":true`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, l, calls := lfpForwardFixture(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{}}\n\n")
			})
			_, err := s.forward(context.Background(), l, []byte(`{"model":"test-model"`+tc.extra+`}`))
			if tc.allow {
				if err != nil || calls.Load() != 1 {
					t.Fatal("valid native format denied", err, calls.Load())
				}
			} else if err == nil || calls.Load() != 0 {
				t.Fatal("unsafe tools reached supplier", err, calls.Load())
			}
		})
	}
}

func TestLFP03ForwardInContextToolManifest(t *testing.T) {
	const manifest = `{"type":"additional_tools","role":"developer","tools":[{"type":"namespace","name":"functions","tools":[{"type":"custom","name":"exec"}]}]}`
	const history = `{"type":"function_call_output","call_id":"keep-id","output":"additional_tools"}`
	s, l, calls := lfpForwardFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input []json.RawMessage
			Tools []struct {
				Type, Name string
				Parameters map[string]any
			}
			Stream bool
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if !body.Stream || len(body.Input) != 1 || string(body.Input[0]) != history {
			t.Errorf("changed non-tool history or streaming: %+v", body)
		}
		var names []string
		for _, tool := range body.Tools {
			names = append(names, tool.Name)
			if tool.Type != "function" || tool.Parameters["type"] != "object" {
				t.Errorf("invalid function schema: %+v", tool)
			}
		}
		if !reflect.DeepEqual(names, []string{"meldloop_exec", "meldloop_apply_patch", "meldloop_write_stdin"}) {
			t.Errorf("unexpected tools: %v", names)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{}}\n\n")
	})
	body := []byte(`{"model":"test-model","stream":true,"input":[` + manifest + `,` + history + `]}`)
	if _, err := s.forward(context.Background(), l, body); err != nil || calls.Load() != 1 {
		t.Fatal("provider request failed", err, calls.Load())
	}
}

func TestLFP03ForwardPrechargeBlocksActualSend(t *testing.T) {
	s, l, calls := lfpForwardFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":2,\"output_tokens\":1}}}\n\n")
	})
	for i := 0; i < 8; i++ {
		if _, e := s.forward(context.Background(), l, lfpForwardBody); e != nil {
			t.Fatal(e)
		}
	}
	if _, e := s.forward(context.Background(), l, lfpForwardBody); !errors.Is(e, ErrLFPBudget) {
		t.Fatal(e)
	}
	if calls.Load() != 8 {
		t.Fatal("request escaped budget", calls.Load())
	}
	reopened, e := OpenLFPBatch(s.batch.directory, s.batch.id)
	if e != nil {
		t.Fatal(e)
	}
	s.batch = reopened
	if _, e = s.forward(context.Background(), l, lfpForwardBody); e == nil || calls.Load() != 8 {
		t.Fatal("restart reset budget")
	}
	snap, e := s.batch.Snapshot()
	if e != nil {
		t.Fatal(e)
	}
	if snap.Remaining("executor") != (LFPBatchLimit{9, 72}) || snap.Remaining("reviewer") != (LFPBatchLimit{2, 16}) {
		t.Fatal("budget shares incorrect")
	}
	for _, q := range snap.Rounds[0].Requests {
		if !q.SentConfirmed || q.State != "response" || len(q.Usage) == 0 || q.Cost != nil {
			t.Fatal("receipt missing or inferred charge")
		}
	}
}
func TestLFP03ForwardUnknownAndLedgerFailureNeverRetry(t *testing.T) {
	for _, kind := range []string{"partial", "timeout", "corrupt", "expired"} {
		t.Run(kind, func(t *testing.T) {
			s, l, calls := lfpForwardFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if kind == "timeout" {
					select {
					case <-r.Context().Done():
					case <-time.After(time.Second):
					}
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "data: {\"type\":\"response.created\"}\n\n")
			})
			switch kind {
			case "corrupt":
				os.WriteFile(filepath.Join(s.batch.directory, "anchor.json"), []byte("{}"), 0600)
			case "expired":
				l.record.Turns[0].DeadlineAt = time.Now().Add(-time.Second)
			case "timeout":
				l.record.Turns[0].DeadlineAt = time.Now().Add(80 * time.Millisecond)
			}
			if _, e := s.forward(context.Background(), l, lfpForwardBody); e == nil {
				t.Fatal("unknown accepted")
			}
			first := calls.Load()
			if kind == "corrupt" || kind == "expired" {
				if first != 0 {
					t.Fatal("preflight sent")
				}
			} else {
				if first != 1 {
					t.Fatal("missing/duplicate send")
				}
			}
			if _, e := s.forward(context.Background(), l, lfpForwardBody); e == nil || calls.Load() != first {
				t.Fatal("unknown retried")
			}
		})
	}
}
func TestLFP03ExternalProviderRequiresLedger(t *testing.T) {
	root := t.TempDir()
	os.Chmod(root, 0700)
	c := LFPExecutionConfig{Root: root, Docker: "/usr/local/bin/docker", AllowedProjects: []string{"project"}, AllowedSubjects: []string{"A"}, TurnTimeoutSeconds: 120, Providers: map[string]LFPProviderConfig{"credential": {URL: "https://example.com/v1/responses", KeyFile: filepath.Join(root, "key"), Model: "model", MaxRequests: 8, AllowExternal: true}}}
	if s, e := NewLFPExecutionService(c, lfpForwardAuthority{}); e == nil {
		_ = s.Close(context.Background())
		t.Fatal("external inference allowed without batch")
	}
}
