package repo

import "errors"

type PMRuleComparison struct {
	Scope       string `json:"scope"`
	Name        string `json:"name"`
	BaselineID  string `json:"baseline_revision"`
	EffectiveID string `json:"effective_revision,omitempty"`
	Result      string `json:"result"`
}

type PMRuleBaseline struct {
	ContextID   string             `json:"context_id"`
	ContextHash string             `json:"context_hash"`
	Result      string             `json:"result"`
	Rules       []PMRuleComparison `json:"rules"`
	Missing     []string           `json:"missing_inputs"`
}

// RuleBaseline compares only rules referenced by the saved context. Reading an
// observation requires current review rights and access to every original source.
func (r *PMRepo) RuleBaseline(actor, issue, contextID string) (PMRuleBaseline, error) {
	var out PMRuleBaseline
	_, err := r.ReadSnapshot(func(s *PMRepo) (any, error) {
		profile, err := s.IssueScope(issue)
		if err != nil {
			return nil, err
		}
		if !hasPM(s.DB, actor, profile.ProjectID, profile.ProjectID, "coordination.review") {
			return nil, pmNotFound
		}
		plan, err := s.StoredTaskContext(actor, issue, contextID)
		if errors.Is(err, pmForbidden) {
			return nil, pmNotFound
		}
		if err != nil {
			return nil, err
		}
		out = PMRuleBaseline{ContextID: plan.ID, ContextHash: plan.InputHash, Result: "no_conflict_in_coverage", Rules: []PMRuleComparison{}, Missing: []string{}}
		for _, missing := range plan.Input.Missing {
			if missing == "dependency_unavailable" {
				out.Missing = append(out.Missing, missing)
			}
		}
		if len(plan.Input.Rules) == 0 {
			out.Missing = append(out.Missing, "baseline_rules")
		}
		for _, saved := range plan.Input.Rules {
			latest, err := currentRule(s.DB, profile.ProjectID, saved.ScopeID, saved.Name)
			if err != nil {
				return nil, err
			}
			item := PMRuleComparison{Scope: saved.ScopeID, Name: saved.Name, BaselineID: saved.ID, EffectiveID: latest.ID}
			switch {
			case latest.ID == saved.ID:
				item.Result = "no_conflict_in_coverage"
			case latest.ID == "" || latest.Version <= saved.Version:
				item.Result = "insufficient_information"
				out.Missing = append(out.Missing, saved.ID)
			default:
				item.Result = "candidate"
				out.Result = "candidate"
			}
			out.Rules = append(out.Rules, item)
		}
		if len(out.Missing) > 0 && out.Result != "candidate" {
			out.Result = "insufficient_information"
		}
		return nil, nil
	})
	if err != nil {
		return PMRuleBaseline{}, err
	}
	return out, nil
}
