package runtime

import (
	"agentflow/internal/domain"
	"encoding/json"
	"errors"
)

type taskContextAuthority interface {
	ResolveTaskContext(actor, issue, id string) (domain.PMContextPlan, error)
	TaskContextRequired(issue string) (bool, error)
	CheckContextSources(actor, issue, id string) error
}

func (s *LFPExecutionService) resolveContext(actor, issue, id string) (domain.PMContextPlan, error) {
	var empty domain.PMContextPlan
	authority, ok := s.authority.(taskContextAuthority)
	if !ok && id == "" {
		return empty, nil
	}
	if !ok {
		return empty, ErrLFPToolDenied
	}
	if id != "" {
		return authority.ResolveTaskContext(actor, issue, id)
	}
	needed, err := authority.TaskContextRequired(issue)
	if err != nil {
		return empty, err
	}
	if needed {
		return empty, errors.New("CONTEXT_ID_REQUIRED")
	}
	return empty, nil
}

func turnInput(plan domain.PMContextPlan, instruction string) (string, error) {
	if plan.ID == "" {
		return instruction, nil
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		return "", err
	}
	return "本回合已加载的项目资料包（JSON）：\n" + string(raw) + "\n\n本回合指令：\n" + instruction, nil
}

// The caller holds s.mu. A resumed native thread retains inputs of its ancestors.
func (s *LFPExecutionService) readContextLineage(actor string, record LFPExecutionRecord) error {
	checked := map[string]bool{}
	seen := map[string]bool{}
	for {
		if seen[record.Admission.ID] {
			return ErrLFPUnknown
		}
		seen[record.Admission.ID] = true
		for _, t := range record.Turns {
			if t.ContextID == "" || checked[t.ContextID] {
				continue
			}
			a, ok := s.authority.(taskContextAuthority)
			if !ok {
				return ErrLFPToolDenied
			}
			if err := a.CheckContextSources(actor, record.Admission.IssueID, t.ContextID); err != nil {
				return err
			}
			checked[t.ContextID] = true
		}
		if record.ResumeFrom == "" {
			return nil
		}
		l := s.sessions[record.ResumeFrom]
		if l == nil {
			return ErrLFPUnknown
		}
		record = l.record
	}
}
