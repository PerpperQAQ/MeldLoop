package httpapi

import (
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"agentflow/internal/authorization"
	"agentflow/internal/repo"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// The operator supplies an already verified, private restored controller directory.
type PMRecoveryView struct {
	Controller string   `json:"controller"`
	Project    string   `json:"project"`
	Subjects   []string `json:"subjects"`
}
type recoveryCommand struct {
	ID          string `json:"id"`
	State       string `json:"state"`
	ExecutionID string `json:"execution_id,omitempty"`
}
type recoveryTask struct {
	Issue    string            `json:"issue_id"`
	Project  string            `json:"project_id"`
	Revision uint64            `json:"revision"`
	Commands []recoveryCommand `json:"commands"`
}

func canonicalRecoveryID(id string) bool {
	v, e := uuid.Parse(id)
	return e == nil && v != uuid.Nil && v.String() == id
}

var recoveryPage = template.Must(template.New("recovery").Parse(`<!doctype html><html lang="zh-CN"><meta charset="utf-8"><title>恢复副本 · MeldLoop</title><h1>任务恢复副本</h1><p>只读 · 指令状态取自备份时点</p><p>任务 {{.Issue}}</p><table><thead><tr><th>指令</th><th>备份时状态</th></tr></thead><tbody>{{range .Commands}}<tr><td>{{.ID}}</td><td>{{.State}}</td></tr>{{end}}</tbody></table></html>`))

// A dedicated router has no writer, executor, worker, model client or mutation routes.
func NewPMRecoveryView(store *repo.Store, v PMRecoveryView, cfg PMConfig) (http.Handler, error) {
	if !canonicalRecoveryID(v.Project) || len(v.Subjects) == 0 || !filepath.IsAbs(v.Controller) || cfg.Origin == "" || cfg.Verifier.Issuer == "" || cfg.Verifier.Audience == "" || len(cfg.Verifier.Keys) == 0 {
		return nil, errors.New("invalid recovery settings")
	}
	for _, actor := range v.Subjects {
		if !canonicalRecoveryID(actor) {
			return nil, errors.New("invalid recovery member")
		}
	}
	root, err := filepath.EvalSymlinks(v.Controller)
	if err != nil || root != v.Controller {
		return nil, errors.New("invalid recovery directory")
	}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		c.Next()
	})
	r.GET("/healthz", func(c *gin.Context) { c.JSON(200, gin.H{"mode": "recovery_read_only"}) })
	identify := func(token string) (string, authorization.Claims, error) {
		claims, e := cfg.Verifier.Verify(token, time.Now())
		if e != nil {
			return "", claims, e
		}
		subject, e := store.PMRepo.ExistingSubject(claims)
		if e != nil || !slices.Contains(v.Subjects, subject.ID) {
			return "", claims, errors.New("member unavailable")
		}
		return subject.ID, claims, nil
	}
	r.POST("/api/pm/v1/session", func(c *gin.Context) {
		if c.GetHeader("Origin") != cfg.Origin {
			c.Status(403)
			return
		}
		token, ok := strings.CutPrefix(c.GetHeader("Authorization"), "Bearer ")
		if !ok {
			c.Status(401)
			return
		}
		_, claims, e := identify(token)
		if e != nil {
			c.Status(403)
			return
		}
		http.SetCookie(c.Writer, &http.Cookie{Name: "__Host-lfp_session", Value: token, Secure: true, HttpOnly: true, Path: "/", Expires: time.Unix(claims.Expires, 0), SameSite: http.SameSiteStrictMode})
		c.JSON(200, gin.H{"read_only": true})
	})
	read := func(c *gin.Context) {
		token, e := c.Cookie("__Host-lfp_session")
		if e != nil {
			c.Status(401)
			return
		}
		actor, _, e := identify(token)
		if e != nil {
			c.Status(403)
			return
		}
		issue := c.Param("issue")
		if !canonicalRecoveryID(issue) {
			c.Status(404)
			return
		}
		_, e = store.PMRepo.ReadSnapshot(func(db *repo.PMRepo) (any, error) {
			if _, err := db.Authorize(actor, v.Project, issue, issue, "history.read", 0); err != nil {
				return nil, err
			}
			task, err := readRecoveryTask(root, v.Project, issue)
			if err != nil {
				return nil, err
			}
			for _, cmd := range task.Commands {
				if cmd.ExecutionID != "" {
					a, err := db.AdmissionRecord(cmd.ExecutionID)
					if err != nil || a.ProjectID != v.Project || a.IssueID != issue {
						return nil, errors.New("invalid recovery admission")
					}
				}
			}
			if strings.HasPrefix(c.Request.URL.Path, "/pm/") {
				c.Header("Content-Type", "text/html; charset=utf-8")
				return nil, recoveryPage.Execute(c.Writer, task)
			}
			c.JSON(200, gin.H{"read_only": true, "data": task})
			return nil, nil
		})
		if e != nil {
			pmReply(c, nil, e)
		}
	}
	r.GET("/api/pm/v1/issues/:issue/execution-task", read)
	r.GET("/pm/recovery/:issue", read)
	return r, nil
}
func readRecoveryTask(controller, project, issue string) (recoveryTask, error) {
	var t recoveryTask
	root, err := os.OpenRoot(controller)
	if err != nil {
		return t, err
	}
	defer root.Close()
	f, err := root.Open("tasks/" + issue + ".json")
	if err != nil {
		return t, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > 8<<20 {
		return t, errors.New("invalid recovery task file")
	}
	b, err := io.ReadAll(io.LimitReader(f, (8<<20)+1))
	if err != nil || json.Unmarshal(b, &t) != nil || t.Issue != issue || t.Project != project || t.Revision == 0 {
		return t, errors.New("invalid recovery task")
	}
	seen := map[string]bool{}
	for _, cmd := range t.Commands {
		if !canonicalRecoveryID(cmd.ID) || seen[cmd.ID] || (cmd.ExecutionID != "" && !canonicalRecoveryID(cmd.ExecutionID)) {
			return t, errors.New("invalid recovery command")
		}
		seen[cmd.ID] = true
	}
	return t, nil
}
