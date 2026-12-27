package runtime

// This candidate-only operator API has no HTTP route, startup configuration or
// automatic caller. It is OFF unless a trusted caller explicitly enables it
// with a separately obtained human approval. No live approval is installed.
// It never instantiates Native, a tool router, or a business workspace.
import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

const LFPDiagnosticPrompt = "这是一次独立的无工具协议诊断。请只回复以下固定文本：LFP03_DIAGNOSTIC_OK。不要调用任何工具，不要读取、创建或修改文件，不要继续任何开发任务。"
const lfpDiagnosticAnswer = "LFP03_DIAGNOSTIC_OK"

// Approval is supplied by a trusted operator after an explicit human decision.
// EvidenceSHA256 identifies the retained approval text; LedgerDigest pins the
// exact frozen state reviewed by that human. This is not a member API token.
type LFPDiagnosticApproval struct {
	ID                     string        `json:"id"`
	EvidenceSHA256         string        `json:"evidence_sha256"`
	LedgerDigest           string        `json:"ledger_digest"`
	OriginalRound          string        `json:"original_round"`
	OriginalRequest        string        `json:"original_request"`
	Scope                  LFPBatchScope `json:"scope"`
	ExpiresAt              time.Time     `json:"expires_at"`
	AcceptPermanentUnknown bool          `json:"accept_permanent_unknown"`
}
type LFPDiagnosticLink struct {
	Approval     LFPDiagnosticApproval `json:"approval"`
	ContextID    string                `json:"context_id"`
	PromptSHA256 string                `json:"prompt_sha256"`
}
type LFPDiagnosticReceipt struct {
	RoundID       string                `json:"round_id"`
	RequestID     string                `json:"request_id"`
	ContextID     string                `json:"context_id"`
	Outcome       string                `json:"outcome"`
	Status        int                   `json:"status"`
	SentConfirmed bool                  `json:"sent_confirmed"`
	Protocol      LFPProviderDiagnostic `json:"protocol"`
	Evidence      LFPResponseEvidence   `json:"evidence"`
}

func lfpDiagnosticProtects(s LFPBatchSnapshot, id string) bool {
	for _, r := range s.Rounds {
		if r.Diagnostic != nil && r.Diagnostic.Approval.OriginalRound == id {
			return true
		}
	}
	return false
}
func lfpValidDigest(v string) bool {
	if len(v) != 64 {
		return false
	}
	for _, c := range v {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}
func validLFPDiagnosticRound(s LFPBatchSnapshot, r LFPBatchRound) bool {
	d := r.Diagnostic
	a := d.Approval
	if r.Participant != "executor" || len(r.Requests) != 1 || a.ID == "" || len(a.ID) > 128 || !a.AcceptPermanentUnknown || !lfpValidDigest(a.EvidenceSHA256) || !lfpValidDigest(a.LedgerDigest) || a.Scope != r.Scope || d.ContextID == "" || d.PromptSHA256 != toolHash([]byte(LFPDiagnosticPrompt)) || a.ExpiresAt.Before(r.ReservedAt) {
		return false
	}
	originalFound := false
	for _, old := range s.Rounds {
		if old.ID == a.OriginalRound && old.Diagnostic == nil && old.State == "unknown" && old.Participant == "executor" && old.Scope == r.Scope && old.ReservedAt.Before(r.ReservedAt) {
			for _, q := range old.Requests {
				if q.ID == a.OriginalRequest && q.State == "unknown" {
					originalFound = true
				}
			}
		}
	}
	q := r.Requests[0]
	switch r.State {
	case "reserved":
		return originalFound && q.State == "reserved" && q.Diagnostic == nil && q.DiagnosticOutcome == ""
	case "unknown":
		return originalFound && q.State == "unknown" && q.Diagnostic != nil && q.DiagnosticOutcome == "unknown"
	case "completed":
		return originalFound && q.State == "response" && q.Diagnostic != nil && q.DiagnosticOutcome == "success"
	case "contained":
		return originalFound && q.State == "response" && q.Diagnostic != nil && q.DiagnosticOutcome == "failed"
	}
	return false
}

// Atomically persists both charges before any send. A diagnostic is permitted
// once per batch, not once per approval ID. No replay method exists.
func (l *LFPBatchLedger) reserveDiagnostic(enabled bool, a LFPDiagnosticApproval) (LFPBatchRound, error) {
	var result LFPBatchRound
	if !enabled || !a.AcceptPermanentUnknown || a.ID == "" || len(a.ID) > 128 || !lfpValidDigest(a.EvidenceSHA256) || !lfpValidDigest(a.LedgerDigest) {
		return result, ErrLFPBudget
	}
	e := l.locked(func(f *lfpBatchFrame) (bool, error) {
		now := time.Now().UTC()
		s := &f.State
		if !s.Spec.allows(a.Scope) || !a.ExpiresAt.After(now) || a.ExpiresAt.Sub(now) > 24*time.Hour || toolHash(mustLFPJSON(*f)) != a.LedgerDigest {
			return false, ErrLFPBudget
		}
		requests := 0
		found := false
		for _, r := range s.Rounds {
			requests += len(r.Requests)
			if r.Diagnostic != nil || r.State == "reserved" {
				return false, ErrLFPBudgetUnknown
			}
			if r.State == "unknown" && r.ID != a.OriginalRound {
				return false, ErrLFPBudgetUnknown
			}
			if r.ID == a.OriginalRound && r.State == "unknown" && r.Scope == a.Scope && r.Participant == "executor" {
				for _, q := range r.Requests {
					if q.ID == a.OriginalRequest && q.State == "unknown" {
						found = true
					}
				}
			}
		}
		remaining := s.Remaining("executor")
		if !found || remaining.Rounds < 1 || remaining.Requests < 1 || len(s.Rounds) >= s.Spec.Total.Rounds || requests >= s.Spec.Total.Requests {
			return false, ErrLFPBudget
		}
		result = LFPBatchRound{ID: uuid.NewString(), Participant: "executor", Key: "diagnostic:" + a.ID, Scope: a.Scope, State: "reserved", ReservedAt: now, DeadlineAt: now.Add(time.Duration(s.Spec.RoundSeconds) * time.Second), Requests: []LFPBatchRequest{{ID: uuid.NewString(), State: "reserved", ReservedAt: now}}, Diagnostic: &LFPDiagnosticLink{Approval: a, ContextID: uuid.NewString(), PromptSHA256: toolHash([]byte(LFPDiagnosticPrompt))}}
		s.Rounds = append(s.Rounds, result)
		return true, nil
	})
	return result, e
}

func (l *LFPBatchLedger) finishDiagnostic(id string, receipt LFPDiagnosticReceipt, usage json.RawMessage) error {
	return l.locked(func(f *lfpBatchFrame) (bool, error) {
		for i := range f.State.Rounds {
			r := &f.State.Rounds[i]
			if r.ID != id {
				continue
			}
			if r.Diagnostic == nil || r.State != "reserved" || len(r.Requests) != 1 || r.Requests[0].State != "reserved" || receipt.RequestID != r.Requests[0].ID || receipt.ContextID != r.Diagnostic.ContextID {
				return false, ErrLFPBudgetUnknown
			}
			q := &r.Requests[0]
			q.SentConfirmed = receipt.SentConfirmed
			q.Diagnostic = &receipt.Protocol
			q.DiagnosticOutcome = receipt.Outcome
			switch receipt.Outcome {
			case "success", "failed":
				if receipt.Status < 100 || receipt.Status > 599 || !receipt.SentConfirmed || !receipt.Protocol.ReadComplete {
					return false, ErrLFPBudgetUnknown
				}
				q.State = "response"
				q.Status = receipt.Status
				q.ResponseHash = receipt.Protocol.ReceivedSHA256
				q.Usage = lfpSafeProviderUsage(usage)
				r.State = "contained"
				if receipt.Outcome == "success" {
					r.State = "completed"
				}
			case "unknown":
				q.State = "unknown"
				r.State = "unknown"
			default:
				return false, ErrLFPBudgetUnknown
			}
			return true, nil
		}
		return false, ErrLFPBudgetUnknown
	})
}

func lfpDiagnosticBody(model string) []byte {
	return mustLFPJSON(map[string]any{"model": model, "instructions": "Perform only the fixed text protocol diagnostic. No tools or external actions.", "input": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_text", "text": LFPDiagnosticPrompt}}}}, "tools": []any{}, "parallel_tool_calls": false, "reasoning": map[string]any{"effort": "high"}, "store": false, "stream": true})
}
func lfpDiagnosticSuccess(status int, contentType string, data []byte) bool {
	if status < 200 || status >= 300 {
		return false
	}
	success := false
	terminals := 0
	for _, raw := range lfpProviderPayloads(data, strings.Contains(contentType, "text/event-stream")) {
		if string(bytes.TrimSpace(raw)) == "[DONE]" {
			if terminals != 1 {
				return false
			}
			continue
		}
		var v struct {
			Type     string          `json:"type"`
			Status   string          `json:"status"`
			Error    json.RawMessage `json:"error"`
			Response json.RawMessage `json:"response"`
			Item     struct {
				Type string `json:"type"`
			} `json:"item"`
		}
		if !lfpUniqueJSONObject(raw) || !lfpProtocolKeys(raw, "response") || json.Unmarshal(raw, &v) != nil {
			return false
		}
		if strings.Contains(v.Type, "function_call") || v.Type == "error" || v.Type == "response.failed" || v.Type == "response.incomplete" || v.Status == "failed" || v.Status == "incomplete" || (len(v.Error) != 0 && string(v.Error) != "null") {
			return false
		}
		// Error objects on any response envelope invalidate success, including
		// malformed streams that label the envelope as nonterminal.
		if len(v.Response) != 0 && string(v.Response) != "null" {
			var nested struct {
				Status string          `json:"status"`
				Error  json.RawMessage `json:"error"`
			}
			if json.Unmarshal(v.Response, &nested) != nil ||
				(len(nested.Error) != 0 && string(nested.Error) != "null") ||
				nested.Status == "failed" || nested.Status == "incomplete" || nested.Status == "cancelled" {
				return false
			}
		}
		if v.Item.Type != "" && v.Item.Type != "message" && v.Item.Type != "reasoning" {
			return false
		}
		response := raw
		if v.Type == "response.completed" {
			response = v.Response
		} else if v.Status != "completed" {
			continue
		}
		var r struct {
			Status string          `json:"status"`
			Error  json.RawMessage `json:"error"`
			Output []struct {
				Type    string `json:"type"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"output"`
		}
		terminals++
		if terminals != 1 || json.Unmarshal(response, &r) != nil || r.Status != "completed" || (len(r.Error) != 0 && string(r.Error) != "null") {
			return false
		}
		var text strings.Builder
		for _, o := range r.Output {
			if o.Type == "reasoning" {
				continue
			}
			if o.Type != "message" {
				return false
			}
			for _, c := range o.Content {
				if c.Type != "output_text" {
					return false
				}
				text.WriteString(c.Text)
			}
		}
		success = strings.TrimSpace(text.String()) == lfpDiagnosticAnswer
	}
	return success
}

// RunLFPDiagnostic cannot be enabled through existing service configuration or
// member APIs. Before a future call the operator must verify the approval's
// provenance, freeze the business queue and deploy a compatible ledger reader.
func RunLFPDiagnostic(ctx context.Context, l *LFPBatchLedger, enabled bool, a LFPDiagnosticApproval, p LFPProviderConfig) (LFPDiagnosticReceipt, error) {
	if !enabled || l == nil || p.URL != lfpChatGPTResponsesURL || !p.AllowExternal || p.ChatGPTAuthFile == "" || p.KeyFile != "" || p.Model != a.Scope.Model || p.AccountHash != a.Scope.AccountHash || len(p.AccountHash) != 64 || p.ReasoningEffort != "high" || p.MaxRequests != 1 {
		return LFPDiagnosticReceipt{}, ErrLFPBudget
	}
	headers, e := lfpProviderHeaders(p)
	if e != nil {
		return LFPDiagnosticReceipt{}, e
	}
	transport, e := lfpProviderTransport(p)
	if e != nil {
		return LFPDiagnosticReceipt{}, e
	}
	defer transport.CloseIdleConnections()
	return runLFPDiagnosticHTTP(ctx, l, enabled, a, p, headers, transport)
}
func runLFPDiagnosticHTTP(ctx context.Context, l *LFPBatchLedger, enabled bool, a LFPDiagnosticApproval, p LFPProviderConfig, headers http.Header, transport http.RoundTripper) (LFPDiagnosticReceipt, error) {
	if !enabled || p.Model != a.Scope.Model || ctx.Err() != nil {
		return LFPDiagnosticReceipt{}, ErrLFPBudget
	}
	round, e := l.reserveDiagnostic(enabled, a)
	if e != nil {
		return LFPDiagnosticReceipt{}, e
	}
	receipt := LFPDiagnosticReceipt{RoundID: round.ID, RequestID: round.Requests[0].ID, ContextID: round.Diagnostic.ContextID, Outcome: "unknown"}
	ctx, cancelRound := context.WithDeadline(ctx, round.DeadlineAt)
	defer cancelRound()
	ctx, cancel := context.WithTimeout(ctx, 85*time.Second)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, "POST", p.URL, bytes.NewReader(lfpDiagnosticBody(p.Model)))
	result := lfpEmptyResponse()
	if e == nil {
		req.Header = headers.Clone()
		client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		result = lfpDoResponse(client, req)
	}
	receipt.Status = result.Evidence.Status
	receipt.SentConfirmed = result.Evidence.Sent
	receipt.Protocol = result.diagnostic()
	receipt.Evidence = result.Evidence
	var usage json.RawMessage
	if result.Evidence.Outcome != "unknown" && receipt.SentConfirmed {
		receipt.Outcome = "failed"
		if result.Evidence.Outcome == "completed" && receipt.Protocol.ErrorClass == "" && lfpDiagnosticSuccess(receipt.Status, result.ContentType, result.Data) {
			receipt.Outcome = "success"
		}
		usage = result.Usage
	}
	if lfpSaveResponseEvidence(l.directory, receipt.RequestID, receipt.Evidence) != nil {
		receipt.Outcome = "unknown"
		usage = nil
	}
	if e = l.finishDiagnostic(round.ID, receipt, usage); e != nil {
		return receipt, e
	}
	if receipt.Outcome == "unknown" {
		return receipt, ErrLFPBudgetUnknown
	}
	return receipt, nil
}
