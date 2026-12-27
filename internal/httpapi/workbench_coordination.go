package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/reviewbundle"
	"errors"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"net/http"
	"os"
	"regexp"
	"strings"
)

type workbenchCoordinationHandlers struct {
	*deps
}

func (h *deps) coordinationActor(c *gin.Context) (int64, bool) {
	cookie, err := c.Request.Cookie(authCookieName)
	if err == nil && c.GetHeader("Authorization") == "" && (c.Request.Method == http.MethodGet || coordinationSameOrigin(c)) {
		u, err := h.getAuthClient().ParseSignedUser(cookie.Value)
		if err == nil && u != nil && !u.IsGuest && !authSessionExpired(u) {
			if current, ok := h.repo.UserByLoginName(u.LoginName); ok && current.ID == u.ID && u.ID > 0 {
				return u.ID, true
			}
		}
	}
	c.JSON(403, gin.H{"error": "请在已登录的工作台操作"})
	return 0, false
}
func coordinationSameOrigin(c *gin.Context) bool {
	scheme := "http://"
	if secureRequest(c.Request) {
		scheme = "https://"
	}
	return strings.EqualFold(c.GetHeader("Origin"), scheme+c.Request.Host)
}
func coordError(c *gin.Context, e error) {
	switch {
	case errors.Is(e, repo.ErrCoordInput):
		c.JSON(400, gin.H{"error": e.Error()})
	case errors.Is(e, repo.ErrCoordAccess), errors.Is(e, gorm.ErrRecordNotFound):
		c.JSON(403, gin.H{"error": "项目、任务或权限不可用"})
	case errors.Is(e, repo.ErrCoordStale), errors.Is(e, repo.ErrCoordEvidence):
		c.JSON(409, gin.H{"error": e.Error()})
	default:
		c.JSON(500, gin.H{"error": "协调记录读写失败"})
	}
}
func (h *workbenchCoordinationHandlers) selectedRoute(actor int64) *domain.CoordinationRoute {
	u, ok := h.repo.User(actor)
	if !ok || u.CoordinationRoute == nil || !u.CoordinationRoute.Valid() {
		return nil
	}
	return u.CoordinationRoute
}
func (h *workbenchCoordinationHandlers) requireRoute(c *gin.Context, actor int64, expected domain.CoordinationRoute) bool {
	route := h.selectedRoute(actor)
	if route == nil {
		c.JSON(409, gin.H{"error": "请先在个人配置中选择项目协调模型"})
		return false
	}
	if *route != expected {
		c.JSON(409, gin.H{"error": "模型连接已更改，请刷新后核对"})
		return false
	}
	return true
}
func (h *workbenchCoordinationHandlers) retry(c *gin.Context) {
	a, ok := h.coordinationActor(c)
	if !ok {
		return
	}
	p := c.Param("id")
	var input struct {
		Route domain.CoordinationRoute `json:"route"`
	}
	if !decode(c, &input) || !h.requireRoute(c, a, input.Route) {
		return
	}
	w, e := h.repo.WorkbenchCoordination.RetryCredential(p, c.Param("check"), a, input.Route)
	if e != nil {
		coordError(c, e)
		return
	}
	c.JSON(201, w)
}
func (h *workbenchCoordinationHandlers) handle(c *gin.Context) {
	a, ok := h.coordinationActor(c)
	if !ok {
		return
	}
	p := c.Param("id")
	r := h.repo.WorkbenchCoordination
	c.Header("Cache-Control", "no-store")
	if c.Request.Method == http.MethodGet {
		d, e := r.Desk(p, a)
		if e != nil {
			coordError(c, e)
			return
		}
		route := h.selectedRoute(a)
		c.JSON(200, gin.H{"desk": d, "connected": route != nil, "route": route, "reviewAvailable": os.Getenv("MELDLOOP_DESKTOP_REVIEW_REGISTRY") != "", "historyAvailable": repo.DesktopHistoryAvailable(os.Getenv("MELDLOOP_DESKTOP_HISTORY_ROOT"), p)})
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32000)
	id := c.Param("check")
	var e error
	if id == "" {
		var b struct {
			ReviewFocus string                   `json:"reviewFocus"`
			Budget      *int                     `json:"budget"`
			Route       domain.CoordinationRoute `json:"route"`
			Left        string                   `json:"left"`
			Right       string                   `json:"right"`
		}
		if !decode(c, &b) || !h.requireRoute(c, a, b.Route) {
			return
		}
		var w repo.CoordinationWatch
		budget := 1
		if b.Budget != nil {
			budget = *b.Budget
		}
		w, e = r.ArmSeries(p, a, b.Left, b.Right, b.Route, budget, b.ReviewFocus)
		if e == nil {
			c.JSON(201, w)
			return
		}
	} else if c.Request.Method == http.MethodDelete {
		e = r.Cancel(p, id, a)
	} else {
		var d repo.CoordinationDecision
		if !decode(c, &d) {
			return
		}
		e = r.Confirm(p, id, a, d)
	}
	if e != nil {
		coordError(c, e)
		return
	}
	c.JSON(200, gin.H{"ok": true})
}

func (h *workbenchCoordinationHandlers) history(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	actor, ok := h.coordinationActor(c)
	if !ok {
		return
	}
	identity, ok := h.repo.User(actor)
	if !ok {
		coordError(c, repo.ErrCoordAccess)
		return
	}
	if check := c.Param("check"); check != "" {
		results, err := h.repo.WorkbenchCoordination.HistoryReview(c.Request.Context(), os.Getenv("MELDLOOP_DESKTOP_HISTORY_ROOT"), c.Param("id"), check, actor, identity.LoginName)
		if errors.Is(err, repo.ErrCoordEvidence) {
			c.JSON(409, gin.H{"error": "此恢复副本的固定评审文件不完整，请使用包含评审文件的恢复点"})
			return
		}
		if err != nil {
			coordError(c, err)
			return
		}
		c.JSON(200, gin.H{"checks": results})
		return
	}
	view, err := h.repo.WorkbenchCoordination.History(c.Request.Context(), os.Getenv("MELDLOOP_DESKTOP_HISTORY_ROOT"), c.Param("id"), actor, identity.LoginName)
	if err != nil {
		coordError(c, err)
		return
	}
	c.JSON(200, view)
}

func (h *workbenchCoordinationHandlers) close(c *gin.Context) {
	actor, ok := h.coordinationActor(c)
	if !ok {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1024)
	var input struct {
		Bundle string `json:"bundle"`
	}
	if !decode(c, &input) {
		return
	}
	err := h.repo.WorkbenchCoordination.CloseWithBundle(c.Param("id"), c.Param("check"), actor, reviewbundle.Registry(os.Getenv("MELDLOOP_DESKTOP_REVIEW_REGISTRY")), input.Bundle)
	if err != nil {
		coordError(c, err)
		return
	}
	c.JSON(200, gin.H{"ok": true})
}

// Only expose named test results. Raw build output stays in the trusted registry.
var passedBuildCase = regexp.MustCompile(`(?m)^[ \t]*--- PASS: ([A-Za-z][A-Za-z0-9_./-]{0,159}) \(`)

func (h *workbenchCoordinationHandlers) pendingDelivery(c *gin.Context) {
	actor, ok := h.coordinationActor(c)
	if !ok {
		return
	}
	registry := reviewbundle.Registry(os.Getenv("MELDLOOP_DESKTOP_REVIEW_REGISTRY"))
	bundle, m, err := h.repo.WorkbenchCoordination.PendingDelivery(c.Param("id"), c.Param("check"), actor, registry)
	if err != nil {
		coordError(c, err)
		return
	}
	cases := map[string][]string{}
	for _, check := range m.Checks {
		log, err := registry.Blob(check.Log)
		if err != nil {
			coordError(c, repo.ErrCoordEvidence)
			return
		}
		seen := map[string]bool{}
		for _, match := range passedBuildCase.FindAllSubmatch(log, 128) {
			name := string(match[1])
			if !seen[name] {
				cases[check.Name] = append(cases[check.Name], name)
				seen[name] = true
			}
		}
	}
	c.JSON(200, gin.H{"bundle": bundle, "repository": m.Components.Repository, "main": m.Components.Main, "commits": m.Components.Commits, "checks": m.Checks, "cases": cases, "rules": m.Components.Rules, "stack": m.Stack()})
}
