package runtime

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type intakeFixture struct {
	name, media, encoding, body, old, observed string
	status                                     int
	explicitEncoding, noMedia, lengthMismatch  bool
	headers                                    http.Header
}

const intakeCompleted = `{"id":"resp_synthetic","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"LFP03_DIAGNOSTIC_OK"}]}]}`
const intakeSSE = "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":" + intakeCompleted + "}\n\n"
const intakeError = "event: error\ndata: {\"type\":\"error\",\"code\":\"server_error\",\"message\":\"SYNTHETIC_PRIVATE_BODY\"}\n\n"

func intakeCompressed(t *testing.T, enc, body string) string {
	t.Helper()
	var data bytes.Buffer
	var writer io.WriteCloser
	switch enc {
	case "gzip":
		writer = gzip.NewWriter(&data)
	case "deflate":
		writer = zlib.NewWriter(&data)
	default:
		t.Fatal("unexpected fixture encoding")
	}
	if _, err := writer.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return data.String()
}

func TestLFP03ResponseMatrix(t *testing.T) {
	gz := intakeCompressed(t, "gzip", intakeSSE)
	var padded bytes.Buffer
	paddedWriter := gzip.NewWriter(&padded)
	paddedWriter.Comment = strings.Repeat("x", lfpResponseLimit)
	paddedWriter.Write([]byte(intakeSSE))
	paddedWriter.Close()
	// These two bodies match the real receipt's length only. They are all synthetic.
	page := "<!DOCTYPE html><p>SYNTHETIC_PRIVATE_BODY</p>"
	page += strings.Repeat(" ", 9973-len(page))
	paddedSSE := intakeSSE + ": " + strings.Repeat("x", 9973-len(intakeSSE)-3) + "\n"
	cases := []intakeFixture{
		{name: "sse", media: "text/event-stream", body: intakeSSE, old: "success", observed: "success"},
		{name: "json", media: "application/json", body: intakeCompleted, old: "success", observed: "success"},
		{name: "json-suffix", media: "application/vnd.fixture+json; charset=UTF-8", body: intakeCompleted, old: "success", observed: "success"},
		{name: "sse-case-params", media: "Text/Event-Stream; charset=UTF-8", body: paddedSSE, old: "unknown", observed: "success"},
		{name: "sse-missing-type", noMedia: true, body: paddedSSE, old: "unknown", observed: "success"},
		{name: "sse-octet-stream", media: "application/octet-stream", body: paddedSSE, old: "unknown", observed: "media_body_mismatch"},
		{name: "sse-as-json", media: "application/json", body: intakeSSE, old: "unknown", observed: "media_body_mismatch"},
		{name: "json-no-type", noMedia: true, body: intakeCompleted, old: "success", observed: "success"},
		{name: "html-200", media: "text/html", body: page, old: "unknown", observed: "html_body"},
		{name: "html-labelled-sse", media: "text/event-stream", body: page, old: "unknown", observed: "html_body"},
		{name: "unknown", media: "application/octet-stream", body: "\x01\x02nothing", old: "unknown", observed: "unrecognized_body"},
		{name: "gzip-autodecode", media: "text/event-stream", encoding: "gzip", body: gz, old: "success", observed: "success"},
		{name: "gzip-explicit-accept", media: "text/event-stream", encoding: "gzip", body: gz, explicitEncoding: true, old: "unknown", observed: "success"},
		{name: "gzip-no-encoding", media: "text/event-stream", body: gz, old: "unknown", observed: "encoding_missing"},
		{name: "gzip-no-encoding-or-type", noMedia: true, body: gz, old: "unknown", observed: "encoding_missing"},
		{name: "gzip-invalid", media: "text/event-stream", encoding: "gzip", body: "gzip bogus", old: "unknown", observed: "decode_error"},
		{name: "gzip-truncated", media: "text/event-stream", encoding: "gzip", body: gz[:len(gz)-7], old: "unknown", observed: "decode_error"},
		{name: "gzip-size-cap", media: "text/event-stream", encoding: "gzip", body: intakeCompressed(t, "gzip", strings.Repeat("a", (8<<20)+1)), old: "unknown", observed: "decode_limit"},
		{name: "deflate", media: "text/event-stream", encoding: "deflate", body: intakeCompressed(t, "deflate", intakeSSE), old: "unknown", observed: "encoding_unsupported"},
		{name: "undeclared-binary", noMedia: true, body: intakeCompressed(t, "deflate", intakeSSE), old: "unknown", observed: "unrecognized_body"},
		{name: "charset-unsupported", media: "text/event-stream; charset=UTF-16", body: "\xff\xfeS\x00", old: "unknown", observed: "charset_unsupported"},
		{name: "sse-cr-only", media: "text/event-stream", body: strings.ReplaceAll(intakeSSE, "\n", "\r"), old: "unknown", observed: "success"},
		{name: "sse-bom-first-data", media: "text/event-stream", body: "\xef\xbb\xbf" + strings.SplitN(intakeSSE, "\n", 2)[1], old: "unknown", observed: "success"},
		{name: "sse-event-only-discriminator", media: "text/event-stream", body: strings.Replace(intakeSSE, `"type":"response.completed",`, "", 1), old: "unknown", observed: "sse_type_missing"},
		{name: "sse-mixed-error-completed", media: "text/event-stream", body: intakeError + intakeSSE, old: "failed", observed: "terminal_conflict"},
		{name: "sse-mixed-completed-error", media: "text/event-stream", body: intakeSSE + intakeError, old: "failed", observed: "terminal_conflict"},
		{name: "sse-error-only", media: "text/event-stream", body: intakeError, old: "unknown", observed: "provider_error_event"},
		{name: "json-error-only", media: "application/json", body: `{"error":{"code":"invalid_request_error","message":"SYNTHETIC_PRIVATE_BODY"}}`, old: "unknown", observed: "provider_error_event"},
		{name: "sse-completed-eof", media: "text/event-stream", body: strings.TrimSuffix(intakeSSE, "\n\n"), old: "unknown", observed: "sse_unterminated"},
		{name: "sse-completed-then-partial", media: "text/event-stream", body: intakeSSE + strings.TrimSuffix(intakeError, "\n\n"), old: "success", observed: "sse_unterminated"},
		{name: "sse-transport-truncated", media: "text/event-stream", body: intakeSSE, lengthMismatch: true, old: "unknown", observed: "read_incomplete"},
		{name: "sse-done-only", media: "text/event-stream", body: "data: [DONE]\n\n", old: "unknown", observed: "no_terminal"},
		{name: "sse-codex-final-without-full-output", media: "text/event-stream", body: "data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"LFP03_DIAGNOSTIC_OK\"}]}}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_synthetic\"}}\n\n", old: "failed", observed: "terminal_payload_incomplete"},
		{name: "redirect", status: 307, media: "text/plain", body: "local redirect", old: "failed", observed: "redirect_stopped"},
		{name: "http-html-rejection", status: 403, media: "text/html", body: page, old: "failed", observed: "http_rejected"},
	}
	cases = append(cases,
		intakeFixture{name: "json-event-envelope", media: "application/json", body: `{"type":"response.completed","response":{"status":"failed"}}`},
		intakeFixture{name: "nonterminal-code", media: "text/event-stream", body: "data: {\"type\":\"response.created\",\"code\":\"server_error\"}\n\n" + intakeSSE},
		intakeFixture{name: "encoded-size-cap", media: "text/event-stream", encoding: "gzip", body: padded.String(), explicitEncoding: true},
		intakeFixture{name: "bare-code-with-completion", media: "text/event-stream", body: strings.Replace(intakeSSE, `"type":"response.completed"`, `"code":"server_error","type":"response.completed"`, 1)},
		intakeFixture{name: "event-after-completion", media: "text/event-stream", body: intakeSSE + "data: {\"type\":\"response.in_progress\"}\n\n"},
		intakeFixture{name: "duplicate-terminal", media: "text/event-stream", body: intakeSSE + intakeSSE},
		intakeFixture{name: "event-mismatch", media: "text/event-stream", body: strings.Replace(intakeSSE, "event: response.completed", "event: response.failed", 1)},
		intakeFixture{name: "duplicate-key", media: "application/json", body: `{"status":"failed","status":"completed"}`},
		intakeFixture{name: "contradictory-status", media: "text/event-stream", body: strings.Replace(intakeSSE, `"status":"completed"`, `"status":"failed"`, 1)},
		intakeFixture{name: "gzip-explicit-invalid", media: "text/event-stream", encoding: "gzip", body: "bogus", explicitEncoding: true},
		intakeFixture{name: "gzip-explicit-limit", media: "text/event-stream", encoding: "gzip", body: intakeCompressed(t, "gzip", strings.Repeat("x", lfpResponseLimit+1)), explicitEncoding: true},
		intakeFixture{name: "body-limit", media: "text/event-stream", body: intakeSSE + strings.Repeat("x", lfpResponseLimit)},
		intakeFixture{name: "completed-done", media: "text/event-stream", body: intakeSSE + "data: [DONE]\n\n", observed: "success"},
		intakeFixture{name: "terminal-usage-only", media: "text/event-stream", body: "data: {\"type\":\"response.created\",\"response\":{\"usage\":{\"input_tokens\":999}}}\n\n" + intakeSSE, observed: "success"},
	)
	// Reuse the original adversarial bodies with an absent Content-Type. Parser
	// inference must not bypass any existing completion or accounting guard.
	missingCases := map[string]bool{}
	for _, name := range []string{"gzip-autodecode", "gzip-explicit-accept", "gzip-invalid", "gzip-truncated", "gzip-size-cap", "deflate", "sse-cr-only", "sse-bom-first-data", "sse-event-only-discriminator", "sse-mixed-error-completed", "sse-mixed-completed-error", "sse-error-only", "json-error-only", "sse-completed-eof", "sse-completed-then-partial", "sse-transport-truncated", "sse-done-only", "duplicate-terminal", "event-mismatch", "duplicate-key", "contradictory-status", "body-limit", "completed-done", "event-after-completion", "json-event-envelope", "nonterminal-code", "bare-code-with-completion", "html-200", "unknown"} {
		missingCases[name] = true
	}
	for _, tc := range append([]intakeFixture(nil), cases...) {
		if missingCases[tc.name] {
			tc.name = "missing-" + tc.name
			tc.noMedia, tc.media = true, ""
			cases = append(cases, tc)
		}
	}
	cases = append(cases,
		intakeFixture{name: "empty-type", headers: http.Header{"Content-Type": {""}}, body: intakeSSE},
		intakeFixture{name: "duplicate-type-same", headers: http.Header{"Content-Type": {"text/event-stream", "text/event-stream"}}, body: intakeSSE},
		intakeFixture{name: "duplicate-type-conflict", headers: http.Header{"Content-Type": {"text/event-stream", "application/json"}}, body: intakeSSE},
		intakeFixture{name: "invalid-type", media: "text/event-stream; charset=", body: intakeSSE},
		intakeFixture{name: "missing-case-alias-conflict", noMedia: true, body: `{"status":"completed","STATUS":"failed","id":"resp_synthetic"}`},
		intakeFixture{name: "missing-sse-case-alias-conflict", noMedia: true, body: strings.Replace(intakeSSE, `"status":"completed"`, `"status":"completed","Status":"failed"`, 1)},
	)
	for _, tc := range cases {
		for _, entry := range []string{"diagnostic", "forward"} {
			t.Run(tc.name+"/"+entry, func(t *testing.T) {
				want := "unknown"
				if tc.observed == "success" {
					want = "completed"
				}
				if tc.observed == "provider_error_event" {
					want = "provider_failure"
				}
				if tc.status >= 300 {
					want = "http_failure"
				}
				if tc.name == "sse-codex-final-without-full-output" {
					want = "completed"
				}
				handler := func(w http.ResponseWriter, r *http.Request) {
					if r.Method != "POST" {
						t.Error("not POST")
					}
					if tc.noMedia {
						w.Header()["Content-Type"] = nil
					} else {
						w.Header().Set("Content-Type", tc.media)
					}
					if tc.encoding != "" {
						encoding := tc.encoding
						if entry == "forward" && tc.explicitEncoding && encoding == "gzip" {
							encoding = "GZip"
						}
						w.Header().Set("Content-Encoding", encoding)
					}
					for key, values := range tc.headers {
						w.Header()[key] = values
					}
					if tc.lengthMismatch {
						w.Header().Set("Content-Length", strconv.Itoa(len(tc.body)+19))
					}
					status := tc.status
					if status == 0 {
						status = 200
					}
					if status == 307 {
						w.Header().Set("Location", "http://192.0.2.1/never")
					}
					w.WriteHeader(status)
					io.WriteString(w, tc.body)
				}
				var evidence LFPResponseEvidence
				var directory string
				if entry == "diagnostic" {
					ledger, approval, old := lfpDiagnosticFixture(t)
					var calls atomic.Int32
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); handler(w, r) }))
					defer server.Close()
					tr := &http.Transport{DisableCompression: tc.explicitEncoding, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
						if address != server.Listener.Addr().String() {
							t.Error("dial escaped fixture")
							return nil, ErrLFPUnknown
						}
						return (&net.Dialer{}).DialContext(ctx, network, address)
					}}
					defer tr.CloseIdleConnections()
					headers := http.Header{}
					if tc.explicitEncoding {
						headers.Set("Accept-Encoding", "gzip")
					}
					result, err := runLFPDiagnosticHTTP(context.Background(), ledger, true, approval, LFPProviderConfig{URL: server.URL, Model: approval.Scope.Model}, headers, tr)
					evidence = result.Evidence
					directory = ledger.directory
					expected := "unknown"
					if want != "unknown" {
						expected = "failed"
					}
					if want == "completed" && tc.name != "sse-codex-final-without-full-output" {
						expected = "success"
					}
					if result.Outcome != expected || (err != nil) != (expected == "unknown") || calls.Load() != 1 {
						t.Fatalf("diagnostic %s want %s err %v calls %d", result.Outcome, expected, err, calls.Load())
					}
					lfpAssertDiagnosticFrozen(t, ledger, approval, old)
					reopened, err := OpenLFPBatch(ledger.directory, ledger.id)
					if err != nil {
						t.Fatal(err)
					}
					if _, err = runLFPDiagnosticHTTP(context.Background(), reopened, true, approval, LFPProviderConfig{Model: approval.Scope.Model}, headers, tr); err == nil || calls.Load() != 1 {
						t.Fatal("replayed")
					}
				} else {
					s, l, calls := lfpForwardFixture(t, handler)
					reply, err := s.forward(context.Background(), l, lfpForwardBody)
					if (err != nil) != (want == "unknown") || calls.Load() != 1 {
						t.Fatalf("forward expected %s error %v calls %d", want, err, calls.Load())
					}
					if want == "completed" && len(reply.Body) == 0 {
						t.Fatal("native lost body")
					}
					directory = s.config.Root
					if want == "unknown" {
						reopened, e := OpenLFPBatch(s.batch.directory, s.batch.id)
						if e != nil {
							t.Fatal(e)
						}
						s.batch = reopened
						if _, e = s.forward(context.Background(), l, lfpForwardBody); e == nil || calls.Load() != 1 {
							t.Fatal("unknown forward replayed")
						}
					}
					if tc.name == "terminal-usage-only" && len(l.record.Turns[0].ProviderReceipts[0].Usage) != 0 {
						t.Fatal("nonterminal usage recorded")
					}
				}
				files, err := filepath.Glob(filepath.Join(directory, "provider-receipts", "*.json"))
				if err != nil || len(files) != 1 {
					t.Fatal("missing evidence", files, err)
				}
				raw, err := os.ReadFile(files[0])
				if err != nil {
					t.Fatal(err)
				}
				var saved LFPResponseEvidence
				if json.Unmarshal(raw, &saved) != nil {
					t.Fatal("invalid sidecar")
				}
				if entry == "forward" {
					evidence = saved
				} else if saved != evidence {
					t.Fatal("sidecar differs")
				}
				fi, _ := os.Stat(files[0])
				if fi.Mode().Perm() != 0600 {
					t.Fatal("nonprivate evidence")
				}
				for _, secret := range []string{"SYNTHETIC_PRIVATE_BODY", "resp_synthetic", "synthetic-forward-only", "192.0.2.1"} {
					if bytes.Contains(raw, []byte(secret)) {
						t.Fatal("evidence disclosure")
					}
				}
				if tc.name == "encoded-size-cap" && (evidence.Reason != "body_limit" || evidence.EncodedBytes != lfpResponseLimit+1) {
					t.Fatal("encoded bound missing", evidence)
				}
				if evidence.Outcome != want {
					t.Fatalf("outcome %s want %s reason %s", evidence.Outcome, want, evidence.Reason)
				}
				if tc.noMedia && evidence.Media != "missing" {
					t.Fatal("inference rewrote upstream media", evidence)
				}
				if tc.noMedia && want == "completed" && (evidence.MediaHeader != "absent" || evidence.MediaSource != "body") {
					t.Fatal("missing inference provenance", evidence)
				}
				if tc.explicitEncoding && evidence.Encoding != "gzip" {
					t.Fatal("manual gzip branch not exercised", evidence.Encoding)
				}
				if !evidence.Sent || !evidence.FirstByte || evidence.Version != 1 {
					t.Fatal("missing stages", evidence)
				}
				t.Log("REPAIR_RESULT " + string(mustLFPJSON(map[string]any{"case": tc.name, "entry": entry, "evidence": evidence})))
			})
		}
	}
}

func TestLFP03ResponseEvidenceFailureFreezes(t *testing.T) {
	for _, entry := range []string{"diagnostic", "forward"} {
		t.Run(entry, func(t *testing.T) {
			handler := func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, intakeSSE)
			}
			if entry == "forward" {
				s, l, calls := lfpForwardFixture(t, handler)
				os.WriteFile(filepath.Join(s.config.Root, "provider-receipts"), nil, 0600)
				if _, e := s.forward(context.Background(), l, lfpForwardBody); e == nil {
					t.Fatal("unrecorded accepted")
				}
				if _, e := s.forward(context.Background(), l, lfpForwardBody); e == nil || calls.Load() != 1 {
					t.Fatal("replayed")
				}
			} else {
				l, a, old := lfpDiagnosticFixture(t)
				os.WriteFile(filepath.Join(l.directory, "provider-receipts"), nil, 0600)
				server := httptest.NewServer(http.HandlerFunc(handler))
				defer server.Close()
				tr := &http.Transport{}
				defer tr.CloseIdleConnections()
				r, e := runLFPDiagnosticHTTP(context.Background(), l, true, a, LFPProviderConfig{URL: server.URL, Model: a.Scope.Model}, http.Header{}, tr)
				if e == nil || r.Outcome != "unknown" {
					t.Fatal("unrecorded diagnostic accepted")
				}
				lfpAssertDiagnosticFrozen(t, l, a, old)
			}
		})
	}
}

func TestLFP03ResponseTransportStages(t *testing.T) {
	for _, kind := range []string{"tls", "connect", "response_headers", "response_body"} {
		t.Run(kind, func(t *testing.T) {
			var calls atomic.Int32
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if kind == "response_headers" {
					select {
					case <-r.Context().Done():
					case <-time.After(time.Second):
					}
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Content-Length", "99999")
				io.WriteString(w, intakeSSE)
			})
			server := httptest.NewUnstartedServer(handler)
			if kind == "tls" {
				server.StartTLS()
			} else {
				server.Start()
			}
			defer server.Close()
			if kind == "connect" {
				server.Close()
			}
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, "POST", server.URL, strings.NewReader("{}"))
			tr := &http.Transport{}
			defer tr.CloseIdleConnections()
			result := lfpDoResponse(&http.Client{Transport: tr}, req)
			if result.Evidence.Outcome != "unknown" || result.Evidence.Phase != kind {
				t.Fatal("wrong failure stage", result.Evidence)
			}
			if kind == "response_headers" && result.Evidence.Reason != "deadline" {
				t.Fatal("deadline lost")
			}
			if (kind == "connect" || kind == "tls") && (result.Evidence.Sent || calls.Load() != 0) {
				t.Fatal("unsent request marked sent")
			}
			if kind == "response_body" && (!result.Evidence.Sent || result.Evidence.ReadComplete) {
				t.Fatal("truncated read marked complete")
			}
		})
	}
}
