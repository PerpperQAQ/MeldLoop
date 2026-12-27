package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestLFP03ProviderProtocolReceipts(t *testing.T) {
	for _, tc := range []struct {
		name, content, body string
		terminal            bool
	}{
		{"completed", "text/event-stream", "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ok\",\"usage\":{\"total_tokens\":7}}}\n\n", true},
		{"no_space_crlf_multiline", "text/event-stream", ": comment\r\nevent: response.failed\r\ndata:{\"type\":\"response.failed\",\r\ndata:\"response\":{\"id\":\"resp_failed\",\"error\":{\"code\":\"server_error\",\"message\":\"PRIVATE\"}}}\r\n\r\n", true},
		{"incomplete", "text/event-stream", "data: {\"type\":\"response.incomplete\",\"response\":{}}\n\n", true},
		{"error_without_terminal", "text/event-stream", "data: {\"type\":\"error\",\"code\":\"unsupported_parameter\",\"message\":\"PRIVATE\"}\n\n", true},
		{"truncated_json", "text/event-stream", "data: {\"type\":\"response.created\"}\n\ndata: {\"type\":\"response.completed\",\"response\":", false},
		{"no_event_delimiter", "text/event-stream", "data: {\"type\":\"response.completed\",\"response\":{}}\n", false},
		{"html_200", "text/html", "<html>PRIVATE</html>", false},
		{"json_terminal", "application/json", `{"status":"completed","id":"resp_json","usage":{"total_tokens":9}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, l, calls := lfpForwardFixture(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.content)
				io.WriteString(w, tc.body)
			})
			_, err := s.forward(context.Background(), l, lfpForwardBody)
			if (err == nil) != tc.terminal || calls.Load() != 1 {
				t.Fatal("terminal classification", err, calls.Load())
			}
			receipt := l.record.Turns[0].ProviderReceipts[0]
			if receipt.Diagnostic == nil || receipt.Diagnostic.ReceivedSHA256 != toolHash([]byte(tc.body)) || receipt.Diagnostic.ReceivedBytes != len(tc.body) || !receipt.Diagnostic.ReadComplete {
				t.Fatal("missing response diagnostics")
			}
			b, _ := json.Marshal(receipt.Diagnostic)
			if bytes.Contains(b, []byte("PRIVATE")) || len(b) > 1600 {
				t.Fatal("diagnostic leaked body or unbounded data")
			}
			if !tc.terminal {
				if receipt.State != "unknown" || receipt.ResponseHash != "" {
					t.Fatal("diagnostic promoted unknown to completion")
				}
				if _, err = s.forward(context.Background(), l, lfpForwardBody); err == nil || calls.Load() != 1 {
					t.Fatal("unknown request retried")
				}
			}
		})
	}
}

func TestLFP03ProviderDiagnosticRedactionAndBounds(t *testing.T) {
	secret := "PRIVATE_CREDENTIAL_AND_PROMPT_" + strings.Repeat("s", 5000)
	data, _ := json.Marshal(map[string]any{"type": secret, "id": secret, "code": secret, "message": secret, "Authorization": secret, "response": map[string]any{"output": secret}})
	stream := []byte("data:" + string(data) + "\n\n")
	d := lfpProviderDiagnostic("text/event-stream; PRIVATE_CREDENTIAL", stream, false)
	b, _ := json.Marshal(d)
	if len(b) > 1600 || bytes.Contains(b, []byte("PRIVATE")) || d.ReadComplete || d.ErrorClass != "other" || d.ResponseID != "" || len(d.EventTypes) != 1 || d.EventTypes[0] != "other" {
		t.Fatal("untrusted diagnostic leaked", len(b))
	}
	if lfpTerminalProviderResponse(200, "text/event-stream", stream) {
		t.Fatal("unrecognized event promoted")
	}
	raw := []byte(`{"usage":{"input_tokens":5,"total_tokens":7,"secret":"PRIVATE","input_tokens_details":{"cached_tokens":2,"secret":"PRIVATE"}}}`)
	usage := lfpProviderUsage(raw)
	if bytes.Contains(usage, []byte("PRIVATE")) || len(usage) > 200 || !bytes.Contains(usage, []byte("cached_tokens")) {
		t.Fatal("usage not bounded to counters")
	}
	if lfpProviderUsage([]byte(`{"usage":{"total_tokens":-1}}`)) != nil {
		t.Fatal("negative usage accepted")
	}
}
