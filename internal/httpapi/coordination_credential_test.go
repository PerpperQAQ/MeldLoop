package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agentflow/internal/auth"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"github.com/gin-gonic/gin"
)

func TestWorkbenchCoordinationCredentialEndpoint(t *testing.T) {
	t.Setenv("MELDLOOP_CREDENTIAL_SECRET_FILE", "")
	t.Setenv("AGENTFLOW_SESSION_SECRET", strings.Repeat("A", 32))
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, name := range []string{"model-user", "peer-user"} {
		if err := s.PutUser(domain.User{LoginName: name}); err != nil {
			t.Fatal(err)
		}
	}
	u, _ := s.UserByLoginName("model-user")
	peer, _ := s.UserByLoginName("peer-user")
	signer := auth.NewClient(auth.Config{SessionSecret: "session-under-test"})
	token, err := signer.SignUser(&auth.User{ID: u.ID, LoginName: u.LoginName, AuthTime: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	h := usersHandlers{deps: &deps{repo: s, authClient: signer}}
	router := gin.New()
	router.PUT("/users/:id/coordination-credential", h.coordinationCredential)
	router.GET("/users", h.users)
	const key = "test-private-model-key"
	const origin = "https://app.test"
	const save = `{"route":{"provider":"openai","model":"fixture-model"},"coordinationApiKey":"` + key + `"}`
	for _, tc := range []struct {
		name         string
		actor        int64
		origin, body string
		cookie       bool
		want         int
	}{
		{"no session", u.ID, origin, save, false, 403}, {"other origin", u.ID, "https://elsewhere.test", save, true, 403}, {"wrong scheme", u.ID, "http://app.test", save, true, 403}, {"different user", peer.ID, origin, save, true, 403}, {"invalid", u.ID, origin, `{"coordinationApiKey":"bad space"}`, true, 400}, {"oversize", u.ID, origin, `{"coordinationApiKey":"` + strings.Repeat("x", 8200) + `"}`, true, 400}, {"save", u.ID, origin, save, true, 200}, {"ambiguous", u.ID, origin, `{"coordinationApiKey":"another","coordinationApiKeyClear":true}`, true, 400}, {"delete", u.ID, origin, `{"coordinationApiKeyClear":true}`, true, 200}} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("PUT", fmt.Sprintf("%s/users/%d/coordination-credential", origin, tc.actor), strings.NewReader(tc.body))
			req.Header.Set("Origin", tc.origin)
			if tc.cookie {
				req.AddCookie(&http.Cookie{Name: authCookieName, Value: token})
			}
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)
			if res.Code != tc.want || strings.Contains(res.Body.String(), key) {
				t.Fatalf("unexpected response %d or exposed credential", res.Code)
			}
			if tc.want != 200 {
				return
			}
			var user domain.User
			if json.Unmarshal(res.Body.Bytes(), &user) != nil || user.CoordinationAPIKeyConfigured != (tc.name == "save") || res.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("invalid save status")
			}
			dir := httptest.NewRecorder()
			router.ServeHTTP(dir, httptest.NewRequest("GET", origin+"/users", nil))
			if dir.Code != 200 || strings.Contains(dir.Body.String(), key) {
				t.Fatal("invalid public user directory")
			}
		})
	}
}
