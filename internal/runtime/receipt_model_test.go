package runtime

import (
	"agentflow/internal/domain"
	"testing"
)

func TestUsageModelComesFromFinalFrame(t *testing.T) {
	for _, tc := range []struct{ kind, protocol, line, want string }{
		{"codex", "jsonl", `{"type":"turn.completed","model":"reported-c","usage":{"input_tokens":11,"output_tokens":4}}`, "reported-c"},
		{"codex", "jsonl", `{"type":"turn.completed","usage":{"input_tokens":11,"output_tokens":4}}`, ""},
		{"claude-code", "stream-json", `{"type":"result","modelUsage":{"reported-a":{}},"usage":{"input_tokens":11,"output_tokens":4}}`, "reported-a"},
		{"claude-code", "stream-json", `{"type":"result","model":"configured","modelUsage":{"one":{},"two":{}},"usage":{"input_tokens":11,"output_tokens":4}}`, ""},
	} {
		t.Run(tc.kind+tc.want, func(t *testing.T) {
			var received []domain.TelemetryEvent
			a := NewProtocolObserver(domain.ExecutorDefinition{Kind: tc.kind, Protocol: tc.protocol, Model: "configured"}, func(e domain.TelemetryEvent) {
				if e.Name == "usage.final" {
					received = append(received, e)
				}
			})
			a.Handle(domain.TelemetryEvent{Name: "process.stdout", Message: tc.line})
			if len(received) != 1 || received[0].ReceiptModel != tc.want || received[0].Source.Provider != tc.kind {
				t.Fatalf("incorrect receipt attribution: %+v", received)
			}
		})
	}
}
