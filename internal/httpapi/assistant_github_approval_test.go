package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agentflow/internal/auth"
	"agentflow/internal/domain"
	"github.com/gin-gonic/gin"
)

func TestGitHubInteractiveConfirmation(t *testing.T) {
	for _, tc := range []struct {
		tool, args, route, response string
		httpCode                    int
		unknown                     bool
	}{
		{mainBotGitHubCommentAdd, `{"repository":"app","number":7,"body":"ready"}`, "comments", `{"id":99}`, 201, false},
		{mainBotGitHubLabelsAdd, `{"repository":"app","number":7,"labels":["bug"]}`, "labels", `[{"name":"bug"}]`, 200, false},
		{mainBotGitHubCommentAdd, `{"repository":"app","number":7,"body":"ready"}`, "comments", `{}`, 503, true},
	} {
		t.Run(tc.route+http.StatusText(tc.httpCode), func(t *testing.T) {
			f := newGitHubToolFixture(t)
			f.set(githubToolTestToken)
			f.session.ChatSessionID = "booking-approval"
			f.session.Final = make(chan AgentTerminalResult, 1)
			h := assistantHandlers{deps: f.gateway.deps}
			h.deps.authClient = auth.NewClient(auth.Config{SessionSecret: "test-only-approval"})
			api := &fakeGitHubAPI{routes: map[string]func(http.ResponseWriter, *http.Request){"POST /repos/octo/app/issues/7/" + tc.route: githubJSON(tc.httpCode, tc.response)}}
			api.serve(t)
			if txt, failed := callGitHubTool(t, f, tc.tool, tc.args); failed {
				t.Fatal(txt)
			}
			final, ok := f.session.takeFinal()
			if !ok || len(final.Assistant.Drafts) != 1 || len(api.requests) != 0 {
				t.Fatal("expected one approval card before any write")
			}
			draft := final.Assistant.Drafts[0]
			raw, _ := json.Marshal(final.Assistant)
			session := domain.AssistantSession{ID: f.session.ChatSessionID, ProjectID: "workbench", Title: "booking", Messages: []assistantMessage{{Role: "assistant", Content: string(raw)}}}
			if err := h.repo.PutAssistantSession(f.user.ID, session); err != nil {
				t.Fatal(err)
			}
			cookie, err := h.getAuthClient().SignUser(&auth.User{ID: f.user.ID, LoginName: f.user.LoginName, AuthTime: time.Now().UTC()})
			if err != nil {
				t.Fatal(err)
			}
			router := gin.New()
			router.POST("/api/assistant/sessions/:id/github-confirm", h.confirmGitHubAction)
			var card githubApprovalBody
			if err = json.Unmarshal(draft.Body, &card); err != nil {
				t.Fatal(err)
			}
			call := func(body githubApprovalBody, login bool, origin string) *httptest.ResponseRecorder {
				t.Helper()
				b, _ := json.Marshal(map[string]any{"tool": tc.tool, "body": body, "messageIndex": 0, "draftIndex": 0})
				req := httptest.NewRequest("POST", "http://platform.example/api/assistant/sessions/booking-approval/github-confirm", bytes.NewReader(b))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Origin", origin)
				if login {
					req.AddCookie(&http.Cookie{Name: authCookieName, Value: cookie})
				}
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				return w
			}
			const origin = "http://platform.example"
			tampered := card
			tampered.Number = 9
			if w := call(tampered, true, origin); w.Code != 409 {
				t.Fatalf("changed card %d %s", w.Code, w.Body.String())
			}
			if w := call(card, false, origin); w.Code != 403 {
				t.Fatalf("anonymous %d", w.Code)
			}
			project, _ := h.repo.Project("workbench")
			owner := project.OwnerID
			project.OwnerID = owner + 1
			if err = h.repo.PutProject(project); err != nil {
				t.Fatal(err)
			}
			if w := call(card, true, origin); w.Code != 403 {
				t.Fatalf("revoked %d", w.Code)
			}
			project.OwnerID = owner
			if err = h.repo.PutProject(project); err != nil {
				t.Fatal(err)
			}
			if len(api.requests) != 0 {
				t.Fatal("write before valid confirmation")
			}
			w := call(card, true, origin)
			again := call(card, true, origin)
			if tc.unknown {
				if w.Code != 502 || again.Code != 409 {
					t.Fatalf("uncertain result %d/%d", w.Code, again.Code)
				}
			} else if w.Code != 200 || again.Code != 200 || w.Body.String() != again.Body.String() {
				t.Fatalf("confirmation %d/%d %s", w.Code, again.Code, w.Body.String())
			}
			if len(api.requests) != 1 || !strings.HasPrefix(api.requests[0], "POST ") {
				t.Fatal(api.requests)
			}
		})
	}
}
