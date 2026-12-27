package httpapi

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"agentflow/internal/authorization"
	"agentflow/internal/repo"
	rt "agentflow/internal/runtime"
	"agentflow/web"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type PMConfig struct {
	BackupStatusDirectory string
	CoordinationWake      func()
	Verifier              authorization.Verifier
	Origin                string
	SessionSecret         []byte
	CredentialSlots       map[string]repo.PMCredentialSlot
	Execution             *rt.LFPExecutionService
}

type pmHandlers struct {
	repo   *repo.PMRepo
	config PMConfig
}

// NewPM installs a small, enumerated router. It intentionally cannot delegate
// into a legacy handler/engine/background consumer, even for an unknown path.
func NewPM(store *repo.Store, config PMConfig) (*gin.Engine, error) {
	u, e := url.Parse(config.Origin)
	if e != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.User != nil || len(config.SessionSecret) < 32 || config.Verifier.Issuer == "" || config.Verifier.Audience == "" || len(config.Verifier.Keys) == 0 {
		return nil, errors.New("invalid PM identity configuration")
	}
	if e = store.PMRepo.CheckSchema(); e != nil {
		return nil, e
	}
	h := &pmHandlers{store.PMRepo, config}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		defer func() {
			if recover() != nil {
				pmReply(c, nil, &repo.PMError{Status: 500, Code: "INTERNAL_ERROR"})
			}
		}()
		c.Next()
	})
	r.Use(func(c *gin.Context) {
		c.Set("pm_request_id", uuid.NewString())
		c.Header("Cache-Control", "no-store")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Referrer-Policy", "no-referrer")
		c.Header("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'")
		c.Next()
	})
	r.GET("/healthz", func(c *gin.Context) { c.JSON(200, gin.H{"status": "ok", "mode": "pm-v1"}) })
	r.GET("/favicon.ico", func(c *gin.Context) {
		b, e := web.Files.ReadFile("favicon.ico")
		if e != nil {
			c.Status(404)
			return
		}
		c.Data(200, "image/x-icon", b)
	})
	r.POST("/api/pm/v1/session", h.session)
	g := r.Group("/api/pm/v1", h.identity)
	g.GET("/task-search", func(c *gin.Context) {
		rows, err := h.repo.SearchTasks(c.GetString("pm_actor"), c.Query("q"))
		more := len(rows) > 30
		if more {
			rows = rows[:30]
		}
		pmReply(c, gin.H{"items": rows, "more": more}, err)
	})
	g.GET("/me", func(c *gin.Context) {
		revision, e := h.repo.CatalogRevision("connections:" + c.GetString("pm_actor"))
		pmReply(c, gin.H{"subject": c.MustGet("pm_subject"), "csrf_token": h.csrf(c.GetString("pm_assertion")), "connection_directory_revision": revision, "execution_enabled": h.config.Execution != nil}, e)
	})
	g.GET("/me/capabilities", h.capabilities)
	g.GET("/projects", h.projects)
	for _, suffix := range []string{"issues", "search", "export"} {
		g.GET("/projects/:project/"+suffix, h.issues)
	}
	g.GET("/projects/:project/grants", h.grants)
	g.GET("/projects/:project/backup-status", h.backupStatus)
	g.GET("/projects/:project/coordination/compare", func(c *gin.Context) {
		v, err := h.repo.CompareConfirmedSources(c.GetString("pm_actor"), c.Param("project"), c.Query("left"), c.Query("right"))
		pmReply(c, v, err)
	})
	overview := func(c *gin.Context) {
		v, err := h.repo.MemberOverview(c.GetString("pm_actor"), c.Param("project"), c.Param("item"))
		pmReply(c, v, err)
	}
	g.GET("/projects/:project/delivery", func(c *gin.Context) {
		v, e := h.repo.ProjectDelivery(c.GetString("pm_actor"), c.Param("project"))
		pmReply(c, v, e)
	})
	g.GET("/projects/:project/knowledge", func(c *gin.Context) {
		v, e := h.repo.MemberKnowledge(c.GetString("pm_actor"), c.Param("project"))
		pmReply(c, v, e)
	})
	g.GET("/projects/:project/overview", overview)
	g.GET("/projects/:project/overview/items/:item", overview)
	g.GET("/projects/:project/impact-plans", func(c *gin.Context) {
		v, e := h.repo.ImpactPlans(c.GetString("pm_actor"), c.Param("project"), "")
		pmReply(c, v, e)
	})
	g.GET("/issues/:issue/impact-plans", func(c *gin.Context) {
		v, e := h.repo.ImpactPlans(c.GetString("pm_actor"), "", c.Param("issue"))
		pmReply(c, v, e)
	})
	g.GET("/projects/:project/reminder-policy", func(c *gin.Context) {
		v, e := h.repo.ReminderPolicy(c.GetString("pm_actor"), c.Param("project"))
		pmReply(c, v, e)
	})
	g.POST("/projects/:project/reminders/sync", func(c *gin.Context) {
		v, e := h.repo.MemberReminders(c.GetString("pm_actor"), c.Param("project"), "")
		pmReply(c, v, e)
	})
	g.GET("/projects/:project/reminders/:id", func(c *gin.Context) {
		v, e := h.repo.MemberReminders(c.GetString("pm_actor"), c.Param("project"), c.Param("id"))
		pmReply(c, v, e)
	})
	g.GET("/projects/:project/connections", h.connections)
	g.GET("/projects/:project/history-requests", h.requests)
	g.GET("/issues/:issue", h.issue)
	g.GET("/issues/:issue/history", h.history)
	g.GET("/issues/:issue/comments", h.comments)
	g.GET("/issues/:issue/events", h.events)
	g.GET("/operations/:operation", h.operation)
	g.GET("/issues/:issue/rule-candidates", func(c *gin.Context) { h.read(c, "rule-candidates") })
	for _, path := range []string{"/projects/:project/checks", "/projects/:project/checks/:check"} {
		g.GET(path, func(c *gin.Context) {
			v, err := h.repo.ProjectChecks(c.GetString("pm_actor"), c.Param("project"), c.Param("check"))
			pmReply(c, v, err)
		})
	}
	for _, path := range []string{"/issues/:issue/checks", "/issues/:issue/checks/:check"} {
		g.GET(path, func(c *gin.Context) {
			v, e := h.repo.CoordinationChecks(c.GetString("pm_actor"), c.Param("issue"), c.Param("check"))
			pmReply(c, v, e)
		})
	}
	g.GET("/issues/:issue/handoff-brief", func(c *gin.Context) {
		v, err := h.repo.HandoffBrief(c.GetString("pm_actor"), c.Param("issue"))
		pmReply(c, v, err)
	})
	g.GET("/issues/:issue/context", func(c *gin.Context) { h.read(c, "context") })
	g.GET("/issues/:issue/contexts/:context", func(c *gin.Context) {
		v, e := h.repo.StoredTaskContext(c.GetString("pm_actor"), c.Param("issue"), c.Param("context"))
		pmReply(c, v, e)
	})
	g.GET("/issues/:issue/contexts/:context/rule-baseline", func(c *gin.Context) {
		v, err := h.repo.RuleBaseline(c.GetString("pm_actor"), c.Param("issue"), c.Param("context"))
		pmReply(c, v, err)
	})
	for _, route := range []string{"/decisions/:decision/bundles", "/decisions/:decision/bundles/:bundle"} {
		g.GET(route, func(c *gin.Context) {
			v, e := h.repo.FixedReviews(c.GetString("pm_actor"), c.Param("decision"), c.Param("bundle"))
			pmReply(c, v, e)
		})
	}
	g.GET("/decisions/:decision/development-preview", func(c *gin.Context) {
		v, e := h.repo.DevPreview(c.Request.Context(), c.GetString("pm_actor"), c.Param("decision"))
		pmReply(c, v, e)
	})
	mutations := []struct{ path, action, param string }{
		{"/decisions/:decision/bundles", "bundle.register", "decision"}, {"/bundles/:bundle/actions", "bundle.act", "bundle"},
		{"/checks/:check/decisions", "impact.confirm", "check"}, {"/impact-items/:item", "impact.advance", "item"}, {"/projects/:project/reminder-policy", "reminder.policy", "project"}, {"/projects/:project/rules", "rule.propose", "project"}, {"/rules/:rule/confirm", "rule.confirm", "rule"},
		{"/issues/:issue/participation", "task.participation", "issue"}, {"/issues/:issue/brief", "brief.configure", "issue"}, {"/issues/:issue/contexts", "context.prepare", "issue"},
		{"/projects", "project.create", ""}, {"/projects/:project/issues", "issue.create", "project"},
		{"/issues/:issue/comments", "comment.create", "issue"}, {"/issues/:issue/history-requests", "history.request", "issue"},
		{"/history-requests/:request/decisions", "history.decide", "request"}, {"/grants", "grant.create", ""},
		{"/grants/:grant/revoke", "grant.revoke", "grant"}, {"/connections", "connection.create", ""},
		{"/connections/:connection/reauthorize", "connection.reauthorize", "connection"},
		{"/connections/:connection/grants", "connection.grant", "connection"}, {"/connections/:connection/revoke", "connection.revoke", "connection"},
	}
	for _, route := range mutations {
		g.POST(route.path, h.mutation(route.action, route.param))
	}
	// Explicit local candidate configuration only. Default/public deployments do
	// not install these routes; neither the legacy engine nor a helper is used.
	if config.Execution != nil {
		g.GET("/issues/:issue/execution-task", h.executionTask)
		g.POST("/issues/:issue/execution-commands", h.executionEnqueue)
		g.POST("/issues/:issue/execution-commands/:command/cancel", h.executionCancelQueued)
		g.POST("/issues/:issue/execution-stop", h.executionTaskStop)
		g.POST("/issues/:issue/execution-reconcile", h.executionReconcile)
		if e = config.Execution.StartQueue(); e != nil {
			return nil, e
		}
		g.POST("/issues/:issue/executions", h.executionStart)
		g.GET("/executions/:execution", h.executionRead)
		g.POST("/executions/:execution/turns", h.executionTurn)
		g.POST("/executions/:execution/stop", h.executionStop)
	}
	// Only the built React member page is served. The old platform UI and APIs
	// are not registered in this process.
	files, _ := fs.Sub(web.Files, "native-chat")
	r.GET("/pm/", func(c *gin.Context) {
		b, e := fs.ReadFile(files, "pm.html")
		if e != nil {
			c.Status(503)
			return
		}
		c.Data(200, "text/html; charset=utf-8", b)
	})
	r.GET("/chatbot/assets/*filepath", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		http.StripPrefix("/chatbot/", http.FileServer(http.FS(files))).ServeHTTP(c.Writer, c.Request)
	})
	r.NoRoute(func(c *gin.Context) { pmReply(c, nil, &repo.PMError{Status: 404, Code: "ENTRYPOINT_DISABLED"}) })
	return r, nil
}
func pmReply(c *gin.Context, data any, err error) {
	if err != nil {
		status := 500
		code := "INTERNAL_ERROR"
		var p *repo.PMError
		if errors.As(err, &p) {
			status = p.Status
			code = p.Code
		}
		c.AbortWithStatusJSON(status, gin.H{"request_id": c.GetString("pm_request_id"), "error": gin.H{"code": code}})
		return
	}
	c.JSON(200, gin.H{"request_id": c.GetString("pm_request_id"), "data": data})
}
func (h *pmHandlers) csrf(assertion string) string {
	m := hmac.New(sha256.New, h.config.SessionSecret)
	m.Write([]byte("csrf-v1:" + assertion))
	return hex.EncodeToString(m.Sum(nil))
}
func (h *pmHandlers) session(c *gin.Context) {
	if c.GetHeader("Origin") != h.config.Origin {
		pmReply(c, nil, &repo.PMError{Status: 403, Code: "ORIGIN_REJECTED"})
		return
	}
	token := strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ")
	claims, e := h.config.Verifier.Verify(token, time.Now())
	if e != nil {
		pmReply(c, nil, &repo.PMError{Status: 401, Code: "IDENTITY_REQUIRED"})
		return
	}
	subject, e := h.repo.Subject(claims)
	if e != nil {
		pmReply(c, nil, e)
		return
	}
	http.SetCookie(c.Writer, &http.Cookie{Name: "__Host-lfp_session", Value: token, Path: "/", Expires: time.Unix(claims.Expires, 0), Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	pmReply(c, gin.H{"subject": subject, "csrf_token": h.csrf(token)}, nil)
}
func (h *pmHandlers) identity(c *gin.Context) {
	token, e := c.Cookie("__Host-lfp_session")
	if e != nil {
		pmReply(c, nil, &repo.PMError{Status: 401, Code: "IDENTITY_REQUIRED"})
		return
	}
	claims, e := h.config.Verifier.Verify(token, time.Now())
	if e != nil {
		pmReply(c, nil, &repo.PMError{Status: 401, Code: "IDENTITY_REQUIRED"})
		return
	}
	if c.Request.Method != "GET" {
		if c.GetHeader("Origin") != h.config.Origin {
			pmReply(c, nil, &repo.PMError{Status: 403, Code: "ORIGIN_REJECTED"})
			return
		}
		if !hmac.Equal([]byte(c.GetHeader("X-CSRF-Token")), []byte(h.csrf(token))) {
			pmReply(c, nil, &repo.PMError{Status: 403, Code: "CSRF_REJECTED"})
			return
		}
	}
	subject, e := h.repo.Subject(claims)
	if e != nil {
		pmReply(c, nil, e)
		return
	}
	c.Set("pm_subject", subject)
	c.Set("pm_actor", subject.ID)
	c.Set("pm_assertion", token)
	c.Set("pm_exp", claims.Expires)
	c.Next()
}
func (h *pmHandlers) mutation(action, param string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32768)
		var body repo.PMMutation
		decoder := json.NewDecoder(c.Request.Body)
		decoder.DisallowUnknownFields()
		if decoder.Decode(&body) != nil || decoder.Decode(&struct{}{}) != io.EOF {
			pmReply(c, nil, &repo.PMError{Status: 422, Code: "INVALID_SCHEMA"})
			return
		}
		op, e := h.repo.Mutate(c.GetString("pm_actor"), action, c.Param(param), c.GetHeader("Idempotency-Key"), body, h.config.CredentialSlots)
		if e == nil && (action == "rule.confirm" || action == "brief.configure") && h.config.CoordinationWake != nil {
			h.config.CoordinationWake()
		}
		pmReply(c, op, e)
	}
}
func (h *pmHandlers) read(c *gin.Context, kind string) {
	v, e := h.repo.ReadSnapshot(func(r *repo.PMRepo) (any, error) {
		actor := c.GetString("pm_actor")
		switch kind {
		case "rule-candidates":
			return r.TaskRules(actor, c.Param("issue"))
		case "context":
			return r.ContextPreview(actor, c.Param("issue"))
		case "projects":
			return r.ProjectDirectory(actor)
		case "issues":
			v, e := r.Issues(actor, c.Param("project"))
			return gin.H{"items": v, "count": len(v)}, e
		case "issue":
			return r.Issue(actor, c.Param("issue"))
		case "comments":
			return r.Comments(actor, c.Param("issue"))
		case "history":
			v, e := r.History(actor, c.Param("issue"))
			return gin.H{"messages": v, "scope": "entire_existing_history"}, e
		case "capabilities":
			return r.Capabilities(actor, c.Query("issue_id"))
		case "operation":
			return r.Operation(actor, c.Param("operation"))
		case "grants":
			return r.Grants(actor, c.Param("project"))
		case "connections":
			return r.ConnectionDirectory(actor, c.Param("project"))
		case "requests":
			return r.HistoryRequests(actor, c.Param("project"))
		}
		return nil, &repo.PMError{Status: 404, Code: "ENTRYPOINT_DISABLED"}
	})
	pmReply(c, v, e)
}
func (h *pmHandlers) projects(c *gin.Context)     { h.read(c, "projects") }
func (h *pmHandlers) issues(c *gin.Context)       { h.read(c, "issues") }
func (h *pmHandlers) issue(c *gin.Context)        { h.read(c, "issue") }
func (h *pmHandlers) comments(c *gin.Context)     { h.read(c, "comments") }
func (h *pmHandlers) history(c *gin.Context)      { h.read(c, "history") }
func (h *pmHandlers) capabilities(c *gin.Context) { h.read(c, "capabilities") }
func (h *pmHandlers) operation(c *gin.Context)    { h.read(c, "operation") }
func (h *pmHandlers) grants(c *gin.Context)       { h.read(c, "grants") }
func (h *pmHandlers) connections(c *gin.Context)  { h.read(c, "connections") }
func (h *pmHandlers) requests(c *gin.Context)     { h.read(c, "requests") }
func (h *pmHandlers) events(c *gin.Context) {
	actor := c.GetString("pm_actor")
	issue := c.Param("issue")
	profile, e := h.repo.IssueScope(issue)
	if e != nil {
		pmReply(c, nil, e)
		return
	}
	p, e := h.repo.Authorize(actor, profile.ProjectID, issue, issue, "task.read", 0)
	if e != nil {
		pmReply(c, nil, e)
		return
	}
	revision := p.AuthRevision
	// A grant may expire without any write/auth_revision increment. Bind this
	// stream to the complete current capability set, including private history.
	currentCapabilities := func() ([]byte, error) {
		v, e := h.repo.ReadSnapshot(func(r *repo.PMRepo) (any, error) { return r.Capabilities(actor, issue) })
		if e != nil {
			return nil, e
		}
		// Business mutations advance the project revision without changing access.
		// Include the authority revision and effective capabilities in the cursor.
		snapshot := v.(map[string]any)
		return json.Marshal([]any{snapshot["auth_revision"], snapshot["capabilities"]})
	}
	initial, e := currentCapabilities()
	if e != nil {
		pmReply(c, nil, e)
		return
	}
	cursorID := fmt.Sprintf("%d.%s", revision, h.csrf("cursor:"+authorization.Key(actor, profile.ProjectID, issue, strconv.FormatUint(revision, 10), string(initial))))
	if cursor := c.GetHeader("Last-Event-ID"); cursor != "" {
		if !hmac.Equal([]byte(cursor), []byte(cursorID)) {
			pmReply(c, nil, &repo.PMError{Status: 409, Code: "STALE_CURSOR"})
			return
		}
	}
	c.Header("Content-Type", "text/event-stream")
	c.Header("X-Accel-Buffering", "no")
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		// No cached history/preview payload is replayed. Every event is gated by
		// live capabilities and the same auth revision as its subscriber.
		live, capErr := currentCapabilities()
		if _, e = h.repo.Authorize(actor, profile.ProjectID, issue, issue, "task.read", revision); e != nil || capErr != nil || string(live) != string(initial) || time.Now().Unix() >= c.GetInt64("pm_exp") {
			fmt.Fprint(c.Writer, "event: access_changed\ndata: {}\n\n")
			c.Writer.Flush()
			return
		}
		fmt.Fprintf(c.Writer, "id: %s\nevent: revision\ndata: {\"revision\":%d}\n\n", cursorID, revision)
		c.Writer.Flush()
		select {
		case <-c.Request.Context().Done():
			return
		case <-ticker.C:
		}
	}
}
