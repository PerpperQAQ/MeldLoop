package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/auth"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"github.com/gin-gonic/gin"
)

// Called against the early portable receipt with the real desktop schema.
func TestDesktopHistoryDrill(t *testing.T) {
	root := os.Getenv("LFP_DESKTOP_TEST_ROOT")
	if root == "" {
		t.Skip("requires local desktop-cut drill")
	}
	store, err := repo.OpenRecoveryReader("root@unix(" + filepath.Join(root, "db.sock") + ")/desktop_drill?parseTime=true&charset=utf8mb4")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const project = "booking-team"
	const path = "/api/projects/booking-team/coordination/history"
	signer := auth.NewClient(auth.Config{SessionSecret: "isolated-desktop-history-test"})
	handler := workbenchCoordinationHandlers{deps: &deps{repo: store, authClient: signer}}
	router := gin.New()
	router.GET("/api/projects/:id/coordination/history", handler.history)
	router.GET("/api/projects/:id/coordination/history/:check/review", handler.history)
	request := func(login string, want int, urls ...string) string {
		t.Helper()
		endpoint := path
		if len(urls) > 0 {
			endpoint = urls[0]
		}
		req := httptest.NewRequest("GET", endpoint, nil)
		if login != "" {
			u, ok := store.UserByLoginName(login)
			if !ok {
				t.Fatal(login)
			}
			token, e := signer.SignUser(&auth.User{ID: u.ID, LoginName: u.LoginName, AuthTime: time.Now().UTC()})
			if e != nil {
				t.Fatal(e)
			}
			req.AddCookie(&http.Cookie{Name: authCookieName, Value: token})
		}
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != want || res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s expected %d got %d: %s", login, want, res.Code, res.Body.String())
		}
		return res.Body.String()
	}
	read := func(login string) repo.CoordinationHistory {
		t.Helper()
		var h repo.CoordinationHistory
		if e := json.Unmarshal([]byte(request(login, 200)), &h); e != nil {
			t.Fatal(e)
		}
		return h
	}
	owner := project + "-owner"
	writer := project + "-writer"
	request("", 403)
	request("foreign-team-owner", 403)
	if got := read("shared-viewer"); len(got.Checks) != 1 {
		t.Fatal("viewer could not read early receipt")
	}
	for range 2 {
		snapshot, e := store.AnalyticsRepo.CompanyOverview(t.Context())
		if e != nil {
			t.Fatal(e)
		}
		hits := 0
		for _, line := range snapshot.Usage {
			if line.Project != project {
				continue
			}
			hits++
			if line.Tokens == nil || *line.Tokens != 37 || len(line.Related) != 2 || line.RequestID == "" || line.Outcome != "responded" {
				t.Fatal("incorrect coordination receipt", line)
			}
		}
		if hits != 1 {
			t.Fatal("expected exactly one project usage entry")
		}
	}
	t.Log("repeated enterprise read: exactly 1 entry for 2 source issues, 37 fixture tokens, 1 provider request ID")
	before := read(owner)
	if len(before.Checks) != 1 || !strings.Contains(string(before.Checks[0].Decision), "use milliseconds") {
		t.Fatal("missing decision")
	}
	reviewURL := path + "/" + before.Checks[0].ID + "/review"
	closed := os.Getenv("LFP_DESKTOP_CLOSED_DRILL") == "1"
	if closed {
		if before.Checks[0].State != "closed" || !strings.Contains(request("shared-viewer", 200, reviewURL), "fullstack") {
			t.Fatal("missing closed review")
		}
		request("foreign-team-owner", 403, reviewURL)
	}
	p, ok := store.Project(project)
	if !ok {
		t.Fatal(project)
	}
	w, ok := store.UserByLoginName(writer)
	if !ok {
		t.Fatal(writer)
	}
	p.Members = []domain.ProjectMember{{UserID: w.ID, Role: "member"}}
	if e := store.PutProject(p); e != nil {
		t.Fatal(e)
	}
	request("shared-viewer", 403)
	if len(read(writer).Checks) != 1 {
		t.Fatal("remaining member lost access")
	}
	var d repo.CoordinationDecision
	if e := json.Unmarshal(before.Checks[0].Decision, &d); e != nil {
		t.Fatal(e)
	}
	if e := store.DeleteIssue(d.Tasks[0].IssueID); e != nil {
		t.Fatal(e)
	}
	if closed {
		request("shared-viewer", 403, reviewURL)
		request(owner, 403, reviewURL)
		t.Log("closed review verified before revocation; foreign, revoked and deleted-assignment reads denied")
	}
	after := read(owner)
	if len(after.Checks) != 0 || after.AuthorityVersion == before.AuthorityVersion {
		t.Fatal("deleted task still visible or stale authority")
	}
	store.Close()
	if _, e := store.WorkbenchCoordination.History(t.Context(), os.Getenv("MELDLOOP_DESKTOP_HISTORY_ROOT"), project, w.ID, w.LoginName); e == nil {
		t.Fatal("served history while authority unavailable")
	}
	t.Log("owner and historical viewer read 1 check; revoked and foreign identities 403; remaining member read 1; deleted assignment hid whole decision; unavailable authority denied read")
}
