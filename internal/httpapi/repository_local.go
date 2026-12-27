package httpapi

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"agentflow/internal/domain"
	"github.com/gin-gonic/gin"
)

// A local binding identifies one project and canonical worktree root, independently
// of its remotes. This host path has the same admin boundary as localPath.
func (h *catalogHandlers) saveLocalRepository(c *gin.Context, v domain.Repository, requestedID string) {
	if os.Getenv("MELDLOOP_DESKTOP_LOCAL_REPOSITORIES") != "1" || !h.isPlatformAdmin(c.Request) {
		c.JSON(403, gin.H{"error": "请在个人客户端由平台管理员登记本机工作树"})
		return
	}
	if old, ok := h.repo.Repository(requestedID); ok && old.Provider == "local" && v.LocalPath == "" {
		v.LocalPath = old.LocalPath
	}
	path, err := filepath.EvalSymlinks(v.LocalPath)
	if err != nil || !filepath.IsAbs(path) {
		c.JSON(400, gin.H{"error": "请填写 Git 工作树根目录的绝对路径"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	git := func(args ...string) (string, error) {
		b, e := exec.CommandContext(ctx, "git", append([]string{"-C", path}, args...)...).Output()
		return strings.TrimSpace(string(b)), e
	}
	top, e := git("rev-parse", "--show-toplevel")
	if e != nil || filepath.Clean(top) != path {
		c.JSON(400, gin.H{"error": "目录必须是本机 Git 工作树根目录"})
		return
	}
	if v.DefaultBranch == "" {
		v.DefaultBranch, _ = git("symbolic-ref", "--short", "HEAD")
	}
	if _, e := git("check-ref-format", "refs/heads/"+v.DefaultBranch); e != nil {
		c.JSON(400, gin.H{"error": "分支名无效"})
		return
	}
	if _, e := git("show-ref", "--verify", "--quiet", "refs/heads/"+v.DefaultBranch); e != nil {
		c.JSON(400, gin.H{"error": "本机工作树中没有该分支"})
		return
	}
	sum := sha256.Sum256([]byte(v.ProjectID + "\x00" + path))
	v.ID = fmt.Sprintf("local-%x", sum[:24])
	if old, ok := h.repo.Repository(v.ID); ok && (old.Provider != "local" || old.ProjectID != v.ProjectID || old.LocalPath != path) {
		c.JSON(409, gin.H{"error": "仓库标识已绑定其他来源"})
		return
	}
	if requestedID != "" && requestedID != v.ID {
		c.JSON(409, gin.H{"error": "工作树归属已改变，请重新登记"})
		return
	}
	v.LocalPath = path
	v.GongfengProjectID = ""
	v.WebURL = ""
	v.CloneURL = ""
	v.GitToken = ""
	if v.Name == "" {
		v.Name = filepath.Base(path)
	}
	h.saveRepository(c, v)
}
