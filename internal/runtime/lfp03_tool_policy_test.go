package runtime

import (
	"context"
	"encoding/json"
	"testing"
)

func TestLFP03LongToolTimeoutRequiresRegisteredCommand(t *testing.T) {
	r, _, executor, call := toolFixture(t, "")
	r.enforceRegisteredTimeouts = true
	r.longTestCommands = []string{"node --test booking.test.ts"}
	call.Arguments = json.RawMessage(`{"command":"sleep 100","timeout_ms":120000}`)
	if _, e := r.Dispatch(context.Background(), call); e == nil || executor.calls != 0 {
		t.Fatal("unregistered long command executed")
	}
	call.Arguments = json.RawMessage(`{"command":"node --test booking.test.ts","timeout_ms":120000}`)
	if _, e := r.Dispatch(context.Background(), call); e != nil || executor.calls != 1 {
		t.Fatal("registered test denied", e)
	}
}
