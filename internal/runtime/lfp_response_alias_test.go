package runtime

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// Exercise the production entrances and their persistent budgets. Each malformed
// body has an otherwise valid completion so an ignored alias cannot pass silently.
func TestLFP03ResponseProtocolAliases(t *testing.T) {
	add := func(extra string) string { return strings.TrimSuffix(intakeCompleted, "}") + "," + extra + "}" }
	replace := func(old, next string) string { return strings.Replace(intakeCompleted, old, next, 1) }
	cases := []struct{ name, body string }{
		{"status-conflict", replace(`"status":"completed"`, `"status":"failed","Status":"completed"`)},
		{"status-reversed", replace(`"status":"completed"`, `"Status":"failed","status":"completed"`)},
		{"status-alias-alone", replace(`"status"`, `"STATUS"`)},
		{"status-unicode-long-s", replace(`"status":"completed"`, `"ſtatus":"failed","status":"completed"`)},
		{"status-escaped", replace(`"status":"completed"`, `"\u0053tatus":"failed","status":"completed"`)},
		{"type", add(`"type":"error","Type":"response"`)},
		{"code", add(`"code":"server_error","Code":""`)},
		{"id", replace(`"id":"resp_synthetic"`, `"id":"resp_first","ID":"resp_last"`)},
		{"error", add(`"error":{"code":"server_error"},"Error":null`)},
		{"error-code", add(`"error":{"code":"server_error","Code":"invalid_value"}`)},
		{"response", add(`"response":{"status":"failed"},"Response":null`)},
		{"nested-status", add(`"response":{"status":"failed","Status":"completed"}`)},
		{"nested-error", add(`"response":{"error":{"code":"server_error"},"Error":null}`)},
		{"usage", add(`"usage":{"input_tokens":1},"Usage":{"input_tokens":2}`)},
		{"usage-input", add(`"usage":{"input_tokens":1,"Input_Tokens":2}`)},
		{"usage-output", add(`"usage":{"output_tokens":1,"OUTPUT_TOKENS":2}`)},
		{"usage-total", add(`"usage":{"total_tokens":1,"Total_Tokens":2}`)},
		{"usage-input-details", add(`"usage":{"input_tokens":1,"input_tokens_details":{"cached_tokens":0},"INPUT_TOKENS_DETAILS":{"cached_tokens":1}}`)},
		{"usage-output-details", add(`"usage":{"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0},"Output_Tokens_Details":{"reasoning_tokens":1}}`)},
		{"usage-cached", add(`"usage":{"input_tokens":1,"input_tokens_details":{"cached_tokens":0,"Cached_Tokens":1}}`)},
		{"usage-reasoning", add(`"usage":{"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0,"Reasoning_Tokens":1}}`)},
		{"usage-kelvin-k", add(`"usage":{"input_tokens":1,"input_toKens":2}`)},
		{"output", replace(`"output"`, `"Output"`)},
		{"output-item-type", replace(`"type":"message"`, `"type":"function_call","Type":"message"`)},
		{"output-content", replace(`"content"`, `"Content"`)},
		{"content-type", replace(`"type":"output_text"`, `"type":"refusal","Type":"output_text"`)},
		{"content-text", replace(`"text":"LFP03_DIAGNOSTIC_OK"`, `"text":"wrong","Text":"LFP03_DIAGNOSTIC_OK"`)},
		{"item", add(`"item":{"type":"function_call"},"Item":{"type":"message"}`)},
		{"item-type", add(`"item":{"type":"function_call","Type":"message"}`)},
	}
	for _, tc := range cases {
		for _, stream := range []bool{false, true} {
			name, media, body := "json", "application/json", tc.body
			if stream {
				name, media, body = "sse", "text/event-stream", "data: {\"type\":\"response.completed\",\"response\":"+body+"}\n\n"
			}
			t.Run(tc.name+"/"+name, func(t *testing.T) { lfpCheckAliasEntrances(t, media, body, true) })
		}
	}
	for _, tc := range []struct{ name, body string }{
		{"sse-envelope-type", strings.Replace(intakeSSE, `"type":"response.completed"`, `"type":"response.failed","Type":"response.completed"`, 1)},
		{"sse-envelope-response", "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"failed\"},\"Response\":" + intakeCompleted + "}\n\n"},
		{"nonterminal-alias", "data: {\"type\":\"response.created\",\"response\":{\"Error\":{\"code\":\"server_error\"}}}\n\n" + intakeSSE},
	} {
		t.Run(tc.name, func(t *testing.T) { lfpCheckAliasEntrances(t, "text/event-stream", tc.body, true) })
	}
	// These user-defined keys are not protocol fields at their location. Unknown
	// vendor extensions, metadata, and tool argument strings retain their case.
	control := add(`"metadata":{"status":"failed","Status":"completed","type":1,"Type":2},"vendor":{"usage":1,"Usage":2}`)
	control = strings.Replace(control, `"type":"message"`, `"type":"message","arguments":"{\"status\":1,\"Status\":2}"`, 1)
	t.Run("business-keys-json", func(t *testing.T) { lfpCheckAliasEntrances(t, "application/json", control, false) })
	t.Run("business-keys-sse", func(t *testing.T) {
		lfpCheckAliasEntrances(t, "text/event-stream", "data: {\"type\":\"response.completed\",\"response\":"+control+"}\n\n", false)
	})
}

func lfpCheckAliasEntrances(t *testing.T, media, body string, unknown bool) {
	t.Helper()
	handler := func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", media)
		io.WriteString(w, body)
	}
	for _, entry := range []string{"diagnostic", "forward"} {
		t.Run(entry, func(t *testing.T) {
			want := "completed"
			if unknown {
				want = "unknown"
			}
			var evidence LFPResponseEvidence
			if entry == "diagnostic" {
				ledger, approval, old := lfpDiagnosticFixture(t)
				var calls atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); handler(w, r) }))
				defer server.Close()
				tr := &http.Transport{}
				defer tr.CloseIdleConnections()
				result, err := runLFPDiagnosticHTTP(context.Background(), ledger, true, approval, LFPProviderConfig{URL: server.URL, Model: approval.Scope.Model}, http.Header{}, tr)
				evidence = result.Evidence
				if (err != nil) != unknown || calls.Load() != 1 {
					t.Fatal(result.Outcome, err, calls.Load())
				}
				lfpAssertDiagnosticFrozen(t, ledger, approval, old)
				reopened, err := OpenLFPBatch(ledger.directory, ledger.id)
				if err != nil {
					t.Fatal(err)
				}
				before, _ := reopened.Snapshot()
				if _, err = runLFPDiagnosticHTTP(context.Background(), reopened, true, approval, LFPProviderConfig{URL: server.URL, Model: approval.Scope.Model}, http.Header{}, tr); err == nil || calls.Load() != 1 {
					t.Fatal("diagnostic replayed", err, calls.Load())
				}
				after, _ := reopened.Snapshot()
				if string(mustLFPJSON(before)) != string(mustLFPJSON(after)) {
					t.Fatal("diagnostic frozen state changed")
				}
			} else {
				s, l, calls := lfpForwardFixture(t, handler)
				before, _ := s.batch.Snapshot()
				_, err := s.forward(context.Background(), l, lfpForwardBody)
				if (err != nil) != unknown || calls.Load() != 1 {
					t.Fatal(err, calls.Load())
				}
				paths, _ := filepath.Glob(filepath.Join(s.config.Root, "provider-receipts", "*.json"))
				if len(paths) != 1 {
					t.Fatal(paths)
				}
				raw, err := os.ReadFile(paths[0])
				if err != nil || json.Unmarshal(raw, &evidence) != nil {
					t.Fatal("receipt", err)
				}
				if unknown {
					reopened, err := OpenLFPBatch(s.batch.directory, s.batch.id)
					if err != nil {
						t.Fatal(err)
					}
					s.batch = reopened
					frozen, err := reopened.Snapshot()
					if err != nil {
						t.Fatal(err)
					}
					b, a := before.Remaining("executor"), frozen.Remaining("executor")
					if a.Rounds != b.Rounds || a.Requests != b.Requests-1 || len(frozen.Rounds[0].Requests) != 1 || frozen.Rounds[0].Requests[0].State != "unknown" || !frozen.Rounds[0].Requests[0].SentConfirmed {
						t.Fatal("unknown precharge not retained", frozen)
					}
					if _, err = s.forward(context.Background(), l, lfpForwardBody); err == nil || calls.Load() != 1 {
						t.Fatal("forward replayed", err, calls.Load())
					}
					after, err := reopened.Snapshot()
					if err != nil || string(mustLFPJSON(frozen)) != string(mustLFPJSON(after)) {
						t.Fatal("frozen state changed", err)
					}
				}
			}
			if evidence.Outcome != want {
				t.Fatalf("got %s want %s reason %s", evidence.Outcome, want, evidence.Reason)
			}
		})
	}
}
