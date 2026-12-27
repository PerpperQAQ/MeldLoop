package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"agentflow/internal/authorization"
	"agentflow/internal/repo"
	rt "agentflow/internal/runtime"
	"github.com/google/uuid"
)

func TestS11AuthorizedAlternateConnection(t *testing.T) {
	a := newLFPApplication(t)
	issue := a.f.issue
	a.shutdown(false)
	var config map[string]json.RawMessage
	buf, err := os.ReadFile(a.config)
	if err != nil || json.Unmarshal(buf, &config) != nil {
		t.Fatal("read isolated settings", err)
	}
	var settings rt.LFPExecutionConfig
	if err := json.Unmarshal(config["execution_candidate"], &settings); err != nil {
		t.Fatal(err)
	}
	var secondCalls atomic.Int32
	alternate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondCalls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer alternate.Close()
	ref := "fixture-credential:second-member"
	a.f.config.CredentialSlots["B-slot"] = repo.PMCredentialSlot{IdentityHash: authorization.Key(a.f.config.Verifier.Issuer, "B"), Reference: ref}
	second := settings.Providers["fixture-credential:never-exposed"]
	second.URL = alternate.URL + "/v1/responses"
	second.KeyFile = filepath.Join(a.root, "private", "b-synthetic-key")
	if err := os.WriteFile(second.KeyFile, []byte("synthetic-"+uuid.NewString()), 0600); err != nil {
		t.Fatal(err)
	}
	settings.Providers[ref] = second
	config["credential_slots"], _ = json.Marshal(a.f.config.CredentialSlots)
	config["execution_candidate"], _ = json.Marshal(settings)
	buf, _ = json.Marshal(config)
	if err := os.WriteFile(a.config, buf, 0600); err != nil {
		t.Fatal(err)
	}
	a.start()
	a.f.grant("A", "B", a.f.project, "connection.manage")
	own := a.f.mutation("B", "/connections", map[string]any{"project_id": a.f.project, "name": "B isolated model account", "kind": "personal", "credential_slot": "B-slot", "expected_revision": a.f.directoryRevision("connections:" + a.f.actors["B"].id)}, 200, "").ResultID
	for _, cap := range []string{"task.read", "task.execute", "task.stop", "history.read"} {
		a.f.grant("A", "B", issue, cap)
	}
	a.f.mutation("A", "/connections/"+a.conn+"/grants", map[string]any{"subject_id": a.f.actors["B"].id, "purpose": "execution"}, 200, "")
	a.provider.mu.Lock()
	a.provider.plans["ACCOUNT_OWNER"] = nil
	a.provider.plans["ACCOUNT_HANDOFF"] = nil
	a.provider.mu.Unlock()
	first := a.enqueue03("A", issue, "ACCOUNT_OWNER", "")
	before := a.wait03("A", issue, first, "completed")
	a.stopTask03("A", issue)
	view := a.task03("B", issue)
	code, body := a.request("B", "POST", "/issues/"+issue+"/execution-commands", map[string]any{"expected_task_revision": view.Revision, "connection_id": own, "text": "ACCOUNT_HANDOFF", "takeover_from": before.Execution.ID}, map[string]string{"Idempotency-Key": uuid.NewString()})
	if code != 409 || !bytes.Contains(body, []byte("TASK_CONNECTION_BOUND")) {
		t.Fatal("expected explicit client-facing rejection", code)
	}
	after := a.task03("B", issue)
	if len(after.Commands) != len(view.Commands) || after.Execution.ThreadID != before.Execution.ThreadID || secondCalls.Load() != 0 {
		t.Fatal("rejected switch altered original task")
	}
	next := a.enqueue03("B", issue, "ACCOUNT_HANDOFF", before.Execution.ID)
	result := a.wait03("B", issue, next, "completed")
	if result.Execution.ThreadID != before.Execution.ThreadID || result.Execution.SubjectID != a.f.actors["B"].id || result.ConnectionID != a.conn || secondCalls.Load() != 0 {
		t.Fatal("original binding changed")
	}
	a.stopTask03("B", issue)
	t.Logf("B_owns_alternate=true alternate_connection_differs=%t switch_http=%d response=%s alternate_calls=%d same_connection_handoff=completed same_thread=%s", own != a.conn, code, body, secondCalls.Load(), result.Execution.ThreadID)
}
