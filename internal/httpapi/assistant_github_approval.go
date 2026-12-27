package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"agentflow/internal/repo"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type githubApprovalBody struct {
	ID         string   `json:"approvalId"`
	Repository string   `json:"repository"`
	Target     string   `json:"target"`
	Number     int      `json:"number"`
	Comment    string   `json:"comment,omitempty"`
	Labels     []string `json:"labels,omitempty"`
}

func (h *agentToolGateway) prepareGitHubApproval(s *AgentToolSession, tool, repository, target string, args map[string]any) (string, error) {
	if s.ChatSessionID == "" || s.RunID != "" || s.Final == nil {
		return "", errors.New("请在工作台对话中确认这项 GitHub 写入")
	}
	action := githubApprovalBody{ID: uuid.NewString(), Repository: repository, Target: target}
	var err error
	switch tool {
	case mainBotGitHubCommentAdd:
		action.Number, action.Comment, err = githubCommentArgs(args)
	case mainBotGitHubLabelsAdd:
		action.Number, action.Labels, err = githubLabelsArgs(args)
	default:
		return "", errAgentToolForbidden
	}
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(action)
	if err != nil {
		return "", err
	}
	err = h.repo.CreateGitHubApproval(repo.GitHubApproval{ID: action.ID, UserID: s.User.ID, SessionID: s.ChatSessionID, ProjectID: s.ProjectID, Tool: tool, Body: string(raw)})
	if err != nil {
		return "", errors.New("暂时无法保存 GitHub 确认卡")
	}
	reply := assistantReply{Message: "请核对仓库、编号和写入内容。", Drafts: []assistantDraft{{Tool: tool, Body: raw}}}
	err = s.commitFinal(AgentTerminalResult{Kind: AgentTerminalAssistant, Assistant: &reply})
	if err != nil {
		return "", err
	}
	return "已生成 GitHub 确认卡，等待用户确认。", nil
}

func (h *assistantHandlers) confirmGitHubAction(c *gin.Context) {
	cookie, err := c.Request.Cookie(authCookieName)
	if err != nil {
		c.JSON(403, gin.H{"error": "请先登录工作台"})
		return
	}
	user, err := h.getAuthClient().ParseSignedUser(cookie.Value)
	_, bearer := bearerToken(c.Request)
	if err != nil || user == nil || user.IsGuest || user.ID <= 0 || authSessionExpired(user) || bearer || !botBindingSameOrigin(c) {
		c.JSON(403, gin.H{"error": "请在已登录的客户端确认操作"})
		return
	}
	account, exists := h.repo.User(user.ID)
	if !exists || account.LoginName != user.LoginName {
		c.JSON(403, gin.H{"error": "请重新登录工作台"})
		return
	}
	var input struct {
		Tool         string             `json:"tool"`
		Body         githubApprovalBody `json:"body"`
		MessageIndex int                `json:"messageIndex"`
		DraftIndex   int                `json:"draftIndex"`
	}
	if !decode(c, &input) {
		return
	}
	session := c.Param("id")
	record, err := h.repo.GitHubApproval(user.ID, session, input.Body.ID)
	if err != nil || !h.workbenchProjectAllowed(c, record.ProjectID, user.ID) {
		c.JSON(403, gin.H{"error": "操作不可用"})
		return
	}
	owner, _, err := h.conversationScope(c, session, "", "", user.ID)
	if err != nil {
		c.JSON(403, gin.H{"error": "无权访问当前对话"})
		return
	}
	conv, err := loadAssistantConversation(h.repo, owner, session)
	if err != nil || conv.ProjectID != record.ProjectID || input.MessageIndex < 0 || input.MessageIndex >= len(conv.Messages) {
		c.JSON(409, gin.H{"error": "请重新打开对应的确认卡"})
		return
	}
	var reply assistantReply
	msg := conv.Messages[input.MessageIndex]
	if msg.Role != "assistant" || json.Unmarshal([]byte(msg.Content), &reply) != nil || input.DraftIndex < 0 || input.DraftIndex >= len(reply.Drafts) {
		c.JSON(409, gin.H{"error": "确认卡已更新"})
		return
	}
	draft := reply.Drafts[input.DraftIndex]
	var stored, displayed githubApprovalBody
	if json.Unmarshal([]byte(record.Body), &stored) != nil || json.Unmarshal(draft.Body, &displayed) != nil || input.Tool != record.Tool || draft.Tool != record.Tool || !reflect.DeepEqual(stored, input.Body) || !reflect.DeepEqual(stored, displayed) {
		c.JSON(409, gin.H{"error": "操作内容已更新，请重新核对"})
		return
	}
	gateway := agentToolGateway{deps: h.deps}
	target, err := gateway.resolveProjectGitHubRepo(record.ProjectID, stored.Repository)
	if err != nil || target != stored.Target {
		c.JSON(409, gin.H{"error": "项目绑定的仓库已更新，请重新核对"})
		return
	}
	if record.State == "completed" {
		c.Data(200, "application/json", []byte(record.Result))
		return
	}
	if record.State != "pending" {
		c.JSON(409, gin.H{"error": "已提交过这项操作，请到 GitHub 核对结果"})
		return
	}
	token, err := gateway.githubUserToken(c.Request.Context(), user.ID)
	if err != nil {
		c.JSON(409, gin.H{"error": err.Error()})
		return
	}
	if err = h.repo.MoveGitHubApproval(record.ID, "pending", "executing", ""); err != nil {
		c.JSON(409, gin.H{"error": "操作已由另一请求领取"})
		return
	}
	var result string
	switch record.Tool {
	case mainBotGitHubCommentAdd:
		result, err = githubIssueCommentAdd(c.Request.Context(), token, target, stored.Number, stored.Comment)
	case mainBotGitHubLabelsAdd:
		result, err = githubIssueLabelsAdd(c.Request.Context(), token, target, stored.Number, stored.Labels)
	default:
		err = fmt.Errorf("unknown write operation")
	}
	if err != nil || strings.TrimSpace(result) == "" {
		_ = h.repo.MoveGitHubApproval(record.ID, "executing", "unknown", "")
		c.JSON(502, gin.H{"error": "暂时无法确认写入结果，请到 GitHub 核对"})
		return
	}
	if err = h.repo.MoveGitHubApproval(record.ID, "executing", "completed", result); err != nil {
		c.JSON(503, gin.H{"error": "回执保存失败，请到 GitHub 核对"})
		return
	}
	c.Data(200, "application/json", []byte(result))
}
