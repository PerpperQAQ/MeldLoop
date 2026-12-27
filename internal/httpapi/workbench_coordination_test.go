package httpapi

import (
	"agentflow/internal/auth"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestWorkbenchCoordinationSession(t *testing.T) {
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	signer := auth.NewClient(auth.Config{SessionSecret: "local-test-coordination"})
	h := workbenchCoordinationHandlers{deps: &deps{repo: store, authClient: signer}}
	if err = store.PutUser(domain.User{LoginName: "session-owner"}); err != nil {
		t.Fatal(err)
	}
	u, _ := store.UserByLoginName("session-owner")
	if err = store.PutProject(domain.Project{ID: "session-project", Name: "Coordination", OwnerID: u.ID}); err != nil {
		t.Fatal(err)
	}
	token, err := signer.SignUser(&auth.User{ID: u.ID, LoginName: u.LoginName, AuthTime: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.GET("/:id", h.handle)
	router.POST("/:id/:check/confirm", h.handle)
	for _, tc := range []struct {
		name, method, path, origin, bearer string
		cookie                             bool
		want                               int
	}{
		{"visitor", "GET", "/session-project", "", "", false, 403}, {"session", "GET", "/session-project", "", "", true, 200},
		{"cross project", "GET", "/unknown-project", "", "", true, 403}, {"external origin", "POST", "/session-project/check/confirm", "https://different.test", "", true, 403},
		{"service identity", "POST", "/session-project/check/confirm", "https://app.test", "Bearer service", true, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "https://app.test"+tc.path, strings.NewReader(`{}`))
			req.Header.Set("Origin", tc.origin)
			req.Header.Set("Authorization", tc.bearer)
			if tc.cookie {
				req.AddCookie(&http.Cookie{Name: authCookieName, Value: token})
			}
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)
			if res.Code != tc.want {
				t.Fatalf("status %d", res.Code)
			}
		})
	}
}
