package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func lfpDiagnosticFixture(t *testing.T) (*LFPBatchLedger, LFPDiagnosticApproval, LFPBatchRound) {
	t.Helper()
	l, scope := lfpBatchFixture(t)
	id, e := l.ReserveRound("executor", "original", scope, time.Now().Add(time.Minute))
	if e != nil {
		t.Fatal(e)
	}
	q, e := l.ReserveRequest(id)
	if e != nil {
		t.Fatal(e)
	}
	if e = l.RecordRequest(id, q, true, 0, "", nil); e != nil {
		t.Fatal(e)
	}
	if e = l.FinishRound(id, "unknown"); e != nil {
		t.Fatal(e)
	}
	frame, digest, e := l.read()
	if e != nil {
		t.Fatal(e)
	}
	a := LFPDiagnosticApproval{ID: "synthetic-approval-only", EvidenceSHA256: toolHash([]byte("synthetic human decision")), LedgerDigest: digest, OriginalRound: id, OriginalRequest: q, Scope: scope, ExpiresAt: time.Now().Add(time.Hour), AcceptPermanentUnknown: true}
	return l, a, frame.State.Rounds[0]
}
func lfpAssertDiagnosticFrozen(t *testing.T, l *LFPBatchLedger, a LFPDiagnosticApproval, old LFPBatchRound) {
	t.Helper()
	snap, e := l.Snapshot()
	if e != nil {
		t.Fatal(e)
	}
	if string(mustLFPJSON(snap.Rounds[0])) != string(mustLFPJSON(old)) {
		t.Fatal("original unknown mutated")
	}
	if snap.Remaining("executor") != (LFPBatchLimit{8, 78}) || snap.Remaining("reviewer") != (LFPBatchLimit{2, 16}) {
		t.Fatal("budget was refunded or reviewer share spent", snap.Remaining("executor"), snap.Remaining("reviewer"))
	}
	if e = l.Check("executor", a.Scope); !errors.Is(e, ErrLFPBudgetUnknown) {
		t.Fatal("old queue unfrozen", e)
	}
	if _, e = l.ReserveRound("executor", "normal", a.Scope, time.Now().Add(time.Minute)); !errors.Is(e, ErrLFPBudgetUnknown) {
		t.Fatal("normal round allowed", e)
	}
	if e = l.RecordRequest(old.ID, a.OriginalRequest, true, 200, toolHash([]byte("retroactive")), nil); !errors.Is(e, ErrLFPBudgetUnknown) {
		t.Fatal("original request rewritten", e)
	}
	if e = l.FinishRound(old.ID, "contained"); !errors.Is(e, ErrLFPBudgetUnknown) {
		t.Fatal("original unknown cleared", e)
	}
}

func TestLFP03DiagnosticDefaultOffAndScope(t *testing.T) {
	for _, kind := range []string{"disabled", "no-evidence", "stale-digest", "expired", "no-consent", "wrong-request", "wrong-account", "reviewer-only"} {
		t.Run(kind, func(t *testing.T) {
			l, a, _ := lfpDiagnosticFixture(t)
			before, _ := l.Snapshot()
			enabled := true
			switch kind {
			case "disabled":
				enabled = false
			case "no-evidence":
				a.EvidenceSHA256 = ""
			case "stale-digest":
				a.LedgerDigest = strings.Repeat("0", 64)
			case "expired":
				a.ExpiresAt = time.Now().Add(-time.Second)
			case "no-consent":
				a.AcceptPermanentUnknown = false
			case "wrong-request":
				a.OriginalRequest = "another"
			case "wrong-account":
				a.Scope.AccountHash = strings.Repeat("a", 64)
			case "reviewer-only":
				a.Scope.SubjectID = "reviewer"
			}
			if _, e := l.reserveDiagnostic(enabled, a); e == nil {
				t.Fatal("invalid exception enabled")
			}
			after, _ := l.Snapshot()
			if string(mustLFPJSON(before)) != string(mustLFPJSON(after)) {
				t.Fatal("rejected exception spent or mutated ledger")
			}
		})
	}
	l, a, _ := lfpDiagnosticFixture(t)
	if _, e := RunLFPDiagnostic(context.Background(), l, false, a, LFPProviderConfig{}); e == nil {
		t.Fatal("public operator API default enabled")
	}
	// A new arbitrary endpoint/API key/model is not an approved personal connection.
	for _, p := range []LFPProviderConfig{{URL: "https://example.com", Model: a.Scope.Model}, {URL: lfpChatGPTResponsesURL, AllowExternal: true, KeyFile: "/missing", Model: a.Scope.Model}, {URL: lfpChatGPTResponsesURL, AllowExternal: true, ChatGPTAuthFile: "/missing", Model: "other"}} {
		if _, e := RunLFPDiagnostic(context.Background(), l, true, a, p); e == nil {
			t.Fatal("connection fallback accepted")
		}
	}
}

func TestLFP03DiagnosticHTTPOutcomesAndPermanentFreeze(t *testing.T) {
	complete := `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"LFP03_DIAGNOSTIC_OK"}]}],"usage":{"input_tokens":3,"output_tokens":2}}}` + "\n\n"
	for _, tc := range []struct {
		name, body, want string
		status           int
	}{
		{"completed", complete, "success", 200},
		{"completed-done-marker", complete + "data: [DONE]\n\n", "success", 200},
		{"early-envelope-error", "data: {\"type\":\"response.created\",\"response\":{\"status\":\"in_progress\",\"error\":{}}}\n\n" + complete, "unknown", 200},
		{"error-before-completed", "data: {\"type\":\"error\",\"code\":\"server_error\"}\n\n" + complete, "unknown", 200},
		{"error-after-completed", complete + "data: {\"type\":\"error\",\"code\":\"server_error\"}\n\n", "unknown", 200},
		{"nested-error", strings.Replace(complete, `"status":"completed"`, `"status":"completed","error":{"code":"server_error"}`, 1), "unknown", 200},
		{"contradictory-status", strings.Replace(complete, `"status":"completed"`, `"status":"failed"`, 1), "unknown", 200},
		{"duplicate-terminal", complete + complete, "unknown", 200},
		{"failed-after-completed", complete + "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\"}}\n\n", "unknown", 200},
		{"error-without-terminal", "data: {\"type\":\"error\",\"code\":\"server_error\"}\n\n", "failed", 200},
		{"http-rejection", `{"error":{"code":"invalid_request_error","message":"private-provider-text"}}`, "failed", 400},
		{"failed", "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\"}}\n\n", "failed", 200},
		{"incomplete", "data: {\"type\":\"response.incomplete\",\"response\":{\"status\":\"incomplete\"}}\n\n", "failed", 200},
		{"truncated", strings.TrimSuffix(complete, "\n\n"), "unknown", 200},
		{"no-terminal", "data: {\"type\":\"response.created\"}\n\n", "unknown", 200},
		{"tool-call", strings.Replace(complete, `"type":"message"`, `"type":"function_call"`, 1), "failed", 200},
		{"tool-event", "data: {\"type\":\"response.output_item.added\",\"item\":{\"type\":\"function_call\"}}\n\n" + complete, "failed", 200},
		{"wrong-text", strings.Replace(complete, "LFP03_DIAGNOSTIC_OK", "private-provider-text", 1), "failed", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, a, old := lfpDiagnosticFixture(t)
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				snap, e := l.Snapshot()
				if e != nil || len(snap.Rounds) != 2 || len(snap.Rounds[1].Requests) != 1 || snap.Rounds[1].Diagnostic == nil {
					t.Error("send occurred before durable precharge", e)
				}
				body, _ := io.ReadAll(r.Body)
				var v map[string]json.RawMessage
				if json.Unmarshal(body, &v) != nil {
					t.Error("invalid body")
				}
				if string(v["tools"]) != "[]" || string(v["store"]) != "false" || string(v["stream"]) != "true" || v["previous_response_id"] != nil || v["workspace"] != nil || !strings.Contains(string(body), LFPDiagnosticPrompt) {
					t.Error("diagnostic request scope violated")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer server.Close()
			p := LFPProviderConfig{URL: server.URL, Model: a.Scope.Model}
			tr := &http.Transport{}
			defer tr.CloseIdleConnections()
			r, e := runLFPDiagnosticHTTP(context.Background(), l, true, a, p, http.Header{}, tr)
			if r.Outcome != tc.want || calls.Load() != 1 {
				t.Fatal("outcome/call count", r, e, calls.Load())
			}
			if tc.want == "unknown" && !errors.Is(e, ErrLFPBudgetUnknown) || tc.want != "unknown" && e != nil {
				t.Fatal(e)
			}
			lfpAssertDiagnosticFrozen(t, l, a, old)
			reopened, e := OpenLFPBatch(l.directory, l.id)
			if e != nil {
				t.Fatal(e)
			}
			a.ID = "different-approval-cannot-repeat"
			_, a.LedgerDigest, _ = reopened.read()
			if _, e = runLFPDiagnosticHTTP(context.Background(), reopened, true, a, p, http.Header{}, tr); e == nil || calls.Load() != 1 {
				t.Fatal("restart or new approval replayed")
			}
			raw, _ := os.ReadFile(filepath.Join(l.directory, "journal.jsonl"))
			if strings.Contains(string(raw), "private-provider-text") {
				t.Fatal("body persisted")
			}
		})
	}
}

func TestLFP03DiagnosticConcurrentPrechargeAndCrashNoReplay(t *testing.T) {
	l, a, old := lfpDiagnosticFixture(t)
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			other, e := OpenLFPBatch(l.directory, l.id)
			if e != nil {
				t.Error(e)
				return
			}
			if _, e = other.reserveDiagnostic(true, a); e == nil {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatal("exception not exclusive", wins.Load())
	}
	// Simulate a crash between durable precharge and send. Reopening the same
	// ledger can read it but cannot replay, refund, or allocate another request.
	reopened, e := OpenLFPBatch(l.directory, l.id)
	if e != nil {
		t.Fatal(e)
	}
	lfpAssertDiagnosticFrozen(t, reopened, a, old)
	snap, _ := reopened.Snapshot()
	diag := snap.Rounds[1]
	if _, e = reopened.ReserveRequest(diag.ID); e == nil {
		t.Fatal("second diagnostic request allowed")
	}
	a.ID = "after-crash"
	_, a.LedgerDigest, _ = reopened.read()
	if _, e = reopened.reserveDiagnostic(true, a); e == nil {
		t.Fatal("precharged attempt replayed")
	}
	if e = reopened.FinishRound(diag.ID, "contained"); e == nil {
		t.Fatal("generic containment cleared diagnostic")
	}
}

func TestLFP03DiagnosticTimeoutAndRedirectNoRetry(t *testing.T) {
	for _, kind := range []string{"timeout", "redirect"} {
		t.Run(kind, func(t *testing.T) {
			l, a, old := lfpDiagnosticFixture(t)
			var calls atomic.Int32
			var targetCalls atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { targetCalls.Add(1) }))
			defer target.Close()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if kind == "redirect" {
					http.Redirect(w, r, target.URL, 307)
					return
				}
				select {
				case <-r.Context().Done():
				case <-time.After(time.Second):
				}
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()
			start := time.Now()
			tr := &http.Transport{}
			defer tr.CloseIdleConnections()
			r, e := runLFPDiagnosticHTTP(ctx, l, true, a, LFPProviderConfig{URL: server.URL, Model: a.Scope.Model}, http.Header{}, tr)
			if calls.Load() != 1 || targetCalls.Load() != 0 || time.Since(start) > time.Second {
				t.Fatal("redirect/retry/deadline breach", calls.Load(), targetCalls.Load())
			}
			if kind == "timeout" && (r.Outcome != "unknown" || !errors.Is(e, ErrLFPBudgetUnknown)) {
				t.Fatal(r, e)
			}
			if kind == "redirect" && (r.Outcome != "failed" || e != nil) {
				t.Fatal(r, e)
			}
			lfpAssertDiagnosticFrozen(t, l, a, old)
		})
	}
}

func TestLFP03DiagnosticLedgerFailureBlocksActualSend(t *testing.T) {
	l, a, _ := lfpDiagnosticFixture(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	os.WriteFile(filepath.Join(l.directory, "anchor.json"), []byte("{}"), 0600)
	tr := &http.Transport{}
	defer tr.CloseIdleConnections()
	if _, e := runLFPDiagnosticHTTP(context.Background(), l, true, a, LFPProviderConfig{URL: server.URL, Model: a.Scope.Model}, http.Header{}, tr); e == nil || calls.Load() != 0 {
		t.Fatal("corrupt ledger sent request")
	}
}
