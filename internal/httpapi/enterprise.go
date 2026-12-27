package httpapi

import (
	"encoding/json"
	"io"
	"os"

	"github.com/gin-gonic/gin"
)

// The private desktop grant is separate from platform administration. Re-read it
// for every request so revocation also applies to an already signed-in account.
func desktopReportReader(path string, id int64, login string) bool {
	if path == "" || id <= 0 || login == "" {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 4096 {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return false
	}
	var grant struct {
		Version int    `json:"version"`
		UserID  int64  `json:"userId"`
		Login   string `json:"login"`
	}
	b, err := io.ReadAll(io.LimitReader(f, 4097))
	return err == nil && len(b) <= 4096 && json.Unmarshal(b, &grant) == nil &&
		grant.Version == 1 && grant.UserID == id && grant.Login == login
}

// Only an explicitly provisioned role on the current account can read across projects.
func (h *runsHandlers) companyOverview(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	if _, bearer := bearerToken(c.Request); bearer {
		c.AbortWithStatus(403)
		return
	}
	cookie, err := c.Request.Cookie(authCookieName)
	if err != nil {
		c.AbortWithStatus(401)
		return
	}
	user, err := h.getAuthClient().ParseSignedUser(cookie.Value)
	if err != nil || user == nil || user.IsGuest || authSessionExpired(user) {
		c.AbortWithStatus(401)
		return
	}
	account, found := h.repo.UserByLoginName(user.LoginName)
	allowed := found && account.ID == user.ID && (account.PlatformRole == "enterprise_reader" ||
		desktopReportReader(os.Getenv("MELDLOOP_DESKTOP_REPORT_GRANT"), account.ID, account.LoginName))
	auditAllowed := allowed && desktopReportReader(os.Getenv("MELDLOOP_DESKTOP_AUDIT_GRANT"), account.ID, account.LoginName)
	if c.FullPath() == "/api/enterprise/access" {
		c.JSON(200, gin.H{"allowed": allowed})
		return
	}
	if !allowed {
		c.AbortWithStatus(403)
		return
	}
	if c.FullPath() == "/api/enterprise/audit" {
		if !auditAllowed {
			c.AbortWithStatus(403)
			return
		}
		data, err := h.repo.AnalyticsRepo.AccessHistory(c.Request.Context(), os.Getenv("MELDLOOP_ENTERPRISE_MEMBER_AUDIT") == "view", os.Getenv("MELDLOOP_DESKTOP_ACCESS_JOURNAL"))
		if err != nil {
			c.JSON(500, gin.H{"error": "读取权限记录失败"})
			return
		}
		c.JSON(200, data)
		return
	}
	data, err := h.repo.AnalyticsRepo.CompanyOverview(c.Request.Context())
	if err != nil {
		c.JSON(500, gin.H{"error": "企业数据读取失败"})
		return
	}
	if os.Getenv("MELDLOOP_ENTERPRISE_DEMO") == "1" {
		c.Header("X-MeldLoop-Sample", "enterprise")
	}
	c.JSON(200, data)
}
