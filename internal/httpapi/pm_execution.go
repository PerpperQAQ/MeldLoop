package httpapi

import (
	"agentflow/internal/repo"
	rt "agentflow/internal/runtime"
	"context"
	"encoding/json"
	"errors"
	"github.com/gin-gonic/gin"
	"io"
	"net/http"
	"time"
)

type pmExecutionRequest struct {
	ExpectedRevision *uint64 `json:"expected_revision"`
	ConnectionID     string  `json:"connection_id"`
	Text             string  `json:"text"`
	ResumeFrom       string  `json:"resume_from"`
}

func pmExecutionBody(c *gin.Context, v any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32768)
	d := json.NewDecoder(c.Request.Body)
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		pmReply(c, nil, &repo.PMError{Status: 422, Code: "INVALID_SCHEMA"})
		return false
	}
	return true
}
func pmExecutionError(e error) error {
	if e == nil {
		return nil
	}
	if _, ok := e.(*repo.PMError); ok {
		return e
	}

	if errors.Is(e, rt.ErrLFPCheckpointUnavailable) {
		return &repo.PMError{Status: 409, Code: e.Error()}
	}
	if errors.Is(e, rt.ErrLFPBudget) {
		return &repo.PMError{Status: 409, Code: "BATCH_LIMIT_OR_SCOPE_DENIED"}
	}
	if errors.Is(e, rt.ErrLFPBudgetUnknown) {
		return &repo.PMError{Status: 409, Code: "BATCH_LEDGER_OR_RESULT_UNKNOWN"}
	}
	switch e.Error() {
	case "TASK_CONNECTION_BOUND", "TASK_REVISION_CONFLICT", "TASK_QUEUE_FULL", "HANDOFF_REQUIRES_STOP_AND_CHECKPOINT":
		return &repo.PMError{Status: 409, Code: e.Error()}
	}
	return &repo.PMError{Status: 409, Code: "EXECUTION_UNAVAILABLE_OR_UNRESOLVED"}
}

// Transport identity, private filesystem paths and container management data do
// not form part of the member API. The native transcript has its own read grant.
func pmExecutionView(r rt.LFPExecutionRecord) any {
	return gin.H{"id": r.Admission.ID, "issue_id": r.Admission.IssueID, "connection_id": r.Admission.ConnectionID, "subject_id": r.Admission.SubjectID, "generation": r.Admission.Generation, "state": r.State, "thread_id": r.ThreadID, "turns": r.Turns, "contained": r.Contained, "unknown": r.Unknown, "failure_code": r.FailureCode, "checkpoint_available": len(r.Checkpoint) > 0}
}
func (h *pmHandlers) executionStart(c *gin.Context) {
	var body pmExecutionRequest
	if !pmExecutionBody(c, &body) {
		return
	}
	actor := c.GetString("pm_actor")
	key := c.GetHeader("Idempotency-Key")
	if e := h.config.Execution.CheckStart(c.Request.Context(), actor, c.Param("issue"), body.ConnectionID, body.Text, body.ResumeFrom); e != nil {
		pmReply(c, nil, pmExecutionError(e))
		return
	}
	op, e := h.repo.Mutate(actor, "execution.prepare", c.Param("issue"), key, repo.PMMutation{ExpectedRevision: body.ExpectedRevision, ConnectionID: body.ConnectionID, Text: body.Text, Resource: body.ResumeFrom}, h.config.CredentialSlots)
	if e != nil {
		pmReply(c, nil, e)
		return
	}
	r, e := h.config.Execution.Start(c.Request.Context(), actor, op.ResultID, key, body.Text, body.ResumeFrom)
	if e != nil {
		h.config.Execution.CancelUnstarted(op.ResultID)
	}
	pmReply(c, gin.H{"id": r.Admission.ID, "state": r.State}, pmExecutionError(e))
}
func (h *pmHandlers) executionRead(c *gin.Context) {
	// Copy controller state before taking database locks. Calling the controller
	// under ReadSnapshot can re-enter authorization on another connection and
	// deadlock behind a queued writer. The final grant check still covers output.
	v, e := h.config.Execution.Read(c.Request.Context(), c.GetString("pm_actor"), c.Param("execution"))
	if e != nil {
		pmReply(c, nil, pmExecutionError(e))
		return
	}
	_, e = h.repo.ReadSnapshot(func(r *repo.PMRepo) (any, error) {
		if _, e := r.ExecutionAccess(c.Request.Context(), c.GetString("pm_actor"), c.Param("execution"), "history.read"); e != nil {
			return nil, e
		}
		pmReply(c, pmExecutionView(v), nil)
		return nil, nil
	})
	if e != nil {
		pmReply(c, nil, pmExecutionError(e))
	}
}
func (h *pmHandlers) executionTurn(c *gin.Context) {
	var body struct {
		Text string `json:"text"`
	}
	if !pmExecutionBody(c, &body) {
		return
	}
	r, e := h.config.Execution.Turn(c.Request.Context(), c.GetString("pm_actor"), c.Param("execution"), c.GetHeader("Idempotency-Key"), body.Text)
	pmReply(c, gin.H{"id": r.Admission.ID, "state": r.State}, pmExecutionError(e))
}
func (h *pmHandlers) executionStop(c *gin.Context) {
	var body struct{}
	if !pmExecutionBody(c, &body) {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 35*time.Second)
	defer cancel()
	e := h.config.Execution.Stop(ctx, c.GetString("pm_actor"), c.Param("execution"))
	pmReply(c, gin.H{"stopped": e == nil}, pmExecutionError(e))
}

func (h *pmHandlers) executionTask(c *gin.Context) {
	// Never acquire controller/queue locks or a second DB transaction while
	// holding the response's authorization snapshot.
	task, e := h.config.Execution.Task(c.Request.Context(), c.GetString("pm_actor"), c.Param("issue"))
	if e != nil {
		pmReply(c, nil, pmExecutionError(e))
		return
	}
	_, e = h.repo.ReadSnapshot(func(r *repo.PMRepo) (any, error) {
		profile, e := r.IssueScope(c.Param("issue"))
		if e != nil {
			return nil, e
		}
		if _, e = r.Authorize(c.GetString("pm_actor"), profile.ProjectID, profile.IssueID, profile.IssueID, "history.read", 0); e != nil {
			return nil, e
		}
		var execution any
		if task.Execution != nil {
			execution = pmExecutionView(*task.Execution)
		}
		pmReply(c, gin.H{"issue_id": task.IssueID, "project_id": task.ProjectID, "connection_id": task.ConnectionID, "revision": task.Revision, "commands": task.Commands, "execution": execution}, nil)
		return nil, nil
	})
	if e != nil {
		pmReply(c, nil, pmExecutionError(e))
	}
}
func (h *pmHandlers) executionEnqueue(c *gin.Context) {
	var body struct {
		ExpectedRevision *uint64 `json:"expected_task_revision"`
		ConnectionID     string  `json:"connection_id"`
		Text             string  `json:"text"`
		TakeoverFrom     string  `json:"takeover_from"`
		ContextID        string  `json:"context_id,omitempty"`
	}
	if !pmExecutionBody(c, &body) {
		return
	}
	if body.ExpectedRevision == nil {
		pmReply(c, nil, &repo.PMError{Status: 422, Code: "INVALID_MUTATION"})
		return
	}
	result, e := h.config.Execution.EnqueueContext(c.Request.Context(), c.GetString("pm_actor"), c.Param("issue"), body.ConnectionID, c.GetHeader("Idempotency-Key"), body.Text, body.TakeoverFrom, *body.ExpectedRevision, body.ContextID)
	pmReply(c, result, pmExecutionError(e))
}
func (h *pmHandlers) executionCancelQueued(c *gin.Context) {
	var body struct {
		ExpectedRevision *uint64 `json:"expected_task_revision"`
	}
	if !pmExecutionBody(c, &body) {
		return
	}
	if body.ExpectedRevision == nil {
		pmReply(c, nil, &repo.PMError{Status: 422, Code: "INVALID_MUTATION"})
		return
	}
	e := h.config.Execution.CancelQueued(c.Request.Context(), c.GetString("pm_actor"), c.Param("issue"), c.Param("command"), *body.ExpectedRevision)
	pmReply(c, gin.H{"cancelled": e == nil}, pmExecutionError(e))
}
func (h *pmHandlers) executionTaskStop(c *gin.Context) {
	var body struct{}
	if !pmExecutionBody(c, &body) {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 60*time.Second)
	defer cancel()
	e := h.config.Execution.StopTask(ctx, c.GetString("pm_actor"), c.Param("issue"))
	pmReply(c, gin.H{"stopped": e == nil}, pmExecutionError(e))
}
func (h *pmHandlers) executionReconcile(c *gin.Context) {
	var body struct{}
	if !pmExecutionBody(c, &body) {
		return
	}
	e := h.config.Execution.ReconcileTask(c.Request.Context(), c.GetString("pm_actor"), c.Param("issue"))
	pmReply(c, gin.H{"reconciled": e == nil}, pmExecutionError(e))
}
