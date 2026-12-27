package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/coordination"
	"agentflow/internal/repo"
)

type analysisTransport func(*http.Request) (*http.Response, error)

func (f analysisTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Use the application's event handler and database. Only the provider response
// is substituted. The optional gate lets an external load test sample overlap.
func capacityCoordinationCheck(t *testing.T, a *lfpApplication, page, api string) func() {
	t.Helper()
	f := *a.f
	slot := f.config.CredentialSlots["A-slot"]
	slot.Reference = repo.PMAnalysisCredential
	f.config.CredentialSlots["flash"] = slot
	conn := f.mutation("A", "/connections", map[string]any{"project_id": f.project, "name": "Capacity analysis", "kind": "coordination", "credential_slot": "flash"}, 200, "").ResultID
	var left, right string
	batch := repo.PMAnalysisBatch{ID: "capacity-analysis", Project: f.project, Connection: conn, Issues: [2]string{page, api}, RuleNames: []string{"duration"}, FloorRevision: f.revision(), Limit: 1}
	var calls atomic.Int32
	transport := analysisTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		var input struct{ Messages []struct{ Content string } }
		if r.Method != "POST" || r.URL.Host != "api.deepseek.com" || json.NewDecoder(r.Body).Decode(&input) != nil || len(input.Messages) != 2 {
			return nil, fmt.Errorf("invalid worker request")
		}
		var refs []struct{ Ref, Text string }
		if json.Unmarshal([]byte(input.Messages[1].Content), &refs) != nil || len(refs) != 2 {
			return nil, fmt.Errorf("missing sources")
		}
		facts := map[string]string{refs[0].Ref: refs[0].Text, refs[1].Ref: refs[1].Text}
		if facts[left] != "API sends seconds" || facts[right] != "Page reads seconds" {
			return nil, fmt.Errorf("unexpected source versions")
		}
		if dir := os.Getenv("LFP10_ANALYSIS_LOAD_GATE"); dir != "" {
			if err := os.WriteFile(filepath.Join(dir, "active"), []byte("1"), 0600); err != nil {
				return nil, err
			}
			for {
				if _, err := os.Stat(filepath.Join(dir, "release")); err == nil {
					break
				} else if !os.IsNotExist(err) {
					return nil, err
				}
				select {
				case <-r.Context().Done():
					return nil, r.Context().Err()
				case <-time.After(25 * time.Millisecond):
				}
			}
		}
		msg, _ := json.Marshal(map[string]any{"result": "no_conflict_in_coverage", "refs": []string{left, right}, "explanation": "双方传输单位均为秒。"})
		body, _ := json.Marshal(map[string]any{"id": "local-analysis", "model": "fixture-flash", "usage": map[string]int{"total_tokens": 31}, "choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]string{"content": string(msg)}}}})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(body))), Header: make(http.Header)}, nil
	})
	w, err := coordination.New(f.s.PMRepo, batch, "fixture", transport)
	if err != nil {
		t.Fatal(err)
	}
	f.config.CoordinationWake = w.Wake
	router, err := NewPM(f.s, f.config)
	if err != nil {
		t.Fatal(err)
	}
	f.server = httptest.NewTLSServer(router)
	t.Cleanup(f.server.Close)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return func() {
		left = rule04(&f, api, "API sends seconds")
		right = rule04(&f, page, "Page reads seconds")
		confirm04(&f, left)
		confirm04(&f, right)
		op := f.mutation("A", "/issues/"+page+"/brief", map[string]any{"source_refs": []string{api}}, 200, "")
		var checks struct{ Data []repo.PMCheckView }
		deadline := time.Now().Add(35 * time.Second)
		for {
			raw := f.get("A", "/issues/"+page+"/checks", 200)
			if err := json.Unmarshal(raw, &checks); err != nil {
				t.Fatal(err)
			}
			if len(checks.Data) == 1 && checks.Data[0].ModelState == "completed" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("worker did not complete: %s", raw)
			}
			time.Sleep(50 * time.Millisecond)
		}
		check := checks.Data[0]
		var detail struct{ Data repo.PMCheckView }
		path := "/checks/" + check.ID
		for _, issue := range []string{page, api} {
			raw := f.get("A", "/issues/"+issue+path, 200)
			if err := json.Unmarshal(raw, &detail); err != nil {
				t.Fatal(err)
			}
			u := detail.Data.Usage
			if u == nil || u.ConnectionID != conn || conn == a.conn || u.TotalTokens == nil || *u.TotalTokens != 31 || len(detail.Data.Sources) != 2 || detail.Data.Revision != op.Revision {
				t.Fatal("incorrect accounting or evidence", detail.Data)
			}
		}
		if calls.Load() != 1 {
			t.Fatal("both task views must use the same model request")
		}
		lfpEvidence(t, a.out, "management-under-load", map[string]any{"check": check.ID, "event": check.EventID, "project": f.project, "issues": batch.Issues, "project_connection": conn, "coding_connection": a.conn, "source_versions": []string{left, right}, "usage": detail.Data.Usage, "analysis_requests": calls.Load(), "external_requests": 0})
	}
}
