package repo

import (
	"encoding/json"
	"io"
	"slices"
	"sort"
	"strings"

	"agentflow/internal/domain"
)

// A confirmed source may explicitly describe an exhaustive wire enum or a
// rule for one value of a single-valued dimension (e.g. membership tier).
// Free text and partial facts need further review.
type comparablePMFact struct {
	Format     string   `json:"format"`
	Unit       string   `json:"wire_unit,omitempty"`
	Kind       string   `json:"kind"`
	Object     string   `json:"object"`
	Field      string   `json:"field"`
	Window     string   `json:"window"`
	Domain     string   `json:"domain"`
	Role       string   `json:"role"`
	Values     []string `json:"values"`
	Exhaustive bool     `json:"exhaustive"`
	Dimension  string   `json:"single_valued_dimension"`
	Member     string   `json:"member"`
}

type PMComparedSources struct {
	References  [2]string `json:"input_refs"`
	Result      string    `json:"result"`
	Reason      string    `json:"reason"`
	Unsupported []string  `json:"unsupported_values,omitempty"`
}

func readPMFact(raw string, target *comparablePMFact) bool {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target) == nil && decoder.Decode(new(any)) == io.EOF
}

func comparePMFacts(left, right domain.PMRuleVersion) PMComparedSources {
	out := PMComparedSources{References: [2]string{left.ID, right.ID}, Result: "insufficient_information", Reason: "explicit_comparable_facts_required"}
	var a, b comparablePMFact
	if !readPMFact(left.Body, &a) || !readPMFact(right.Body, &b) {
		return out
	}
	if a.Format != "coord-fact-v1" || b.Format != a.Format || a.Kind != b.Kind || a.Object == "" || b.Object != a.Object || a.Field == "" || b.Field != a.Field || a.Window == "" || b.Window != a.Window || a.Domain == "" || b.Domain != a.Domain {
		return out
	}
	switch a.Kind {
	case "wire_unit":
		if a.Role == "consumer" {
			a, b = b, a
		}
		if a.Role != "producer" || b.Role != "consumer" || a.Dimension != "" || b.Dimension != "" || a.Member != "" || b.Member != "" || a.Exhaustive || b.Exhaustive || len(a.Values) != 0 || len(b.Values) != 0 {
			return out
		}
		if (a.Unit != "seconds" && a.Unit != "minutes") || (b.Unit != "seconds" && b.Unit != "minutes") {
			return out
		}
		if a.Unit == b.Unit {
			out.Result = "no_conflict_in_coverage"
			out.Reason = "wire_units_agree"
		} else {
			out.Result = "candidate"
			out.Reason = "consumer_expects_different_wire_unit"
		}
	case "scoped_rule":
		if a.Unit != "" || b.Unit != "" {
			return out
		}
		if a.Role != "" || b.Role != "" || len(a.Values) > 0 || len(b.Values) > 0 || a.Exhaustive || b.Exhaustive {
			return out
		}
		if a.Dimension != "" && a.Dimension == b.Dimension && a.Member != "" && b.Member != "" && a.Member != b.Member {
			out.Result = "no_conflict_in_coverage"
			out.Reason = "disjoint_values_of_single_valued_dimension"
		}
	case "wire_enum":
		if a.Unit != "" || b.Unit != "" {
			return out
		}
		if a.Dimension != "" || b.Dimension != "" || a.Member != "" || b.Member != "" {
			return out
		}
		if a.Role == "consumer" {
			a, b = b, a
		}
		if a.Role != "producer" || b.Role != "consumer" || !a.Exhaustive || !b.Exhaustive || len(a.Values) == 0 || len(b.Values) == 0 {
			return out
		}
		accepted := make(map[string]bool, len(b.Values))
		for _, v := range b.Values {
			if strings.TrimSpace(v) == "" {
				return out
			}
			accepted[v] = true
		}
		var missing []string
		for _, v := range a.Values {
			if strings.TrimSpace(v) == "" {
				return out
			}
			if !accepted[v] {
				missing = append(missing, v)
			}
		}
		if len(missing) > 0 {
			sort.Strings(missing)
			out.Unsupported = slices.Compact(missing)
			out.Result = "candidate"
			out.Reason = "producer_can_emit_unsupported_values"
		} else {
			out.Result = "no_conflict_in_coverage"
			out.Reason = "all_emitted_values_accepted"
		}
	}
	return out
}

// CompareConfirmedSources is a read-only review. Both references must belong
// to distinct readable tasks in this project and still be effective.
func (r *PMRepo) CompareConfirmedSources(actor, project, left, right string) (PMComparedSources, error) {
	var out PMComparedSources
	_, err := r.ReadSnapshot(func(s *PMRepo) (any, error) {
		if !hasPM(s.DB, actor, project, project, "coordination.review") {
			return nil, pmNotFound
		}
		var sources []domain.PMRuleVersion
		if err := s.DB.Where("project_id=? AND id IN ? AND state='effective'", project, []string{left, right}).Find(&sources).Error; err != nil {
			return nil, err
		}
		if len(sources) != 2 {
			return nil, pmNotFound
		}
		for _, src := range sources {
			if src.ScopeID == project || !hasPM(s.DB, actor, project, src.ScopeID, "task.read") {
				return nil, pmNotFound
			}
		}
		if sources[0].ScopeID == sources[1].ScopeID {
			return nil, pmError(422, "DISTINCT_TASKS_REQUIRED")
		}
		if sources[0].ID != left {
			sources[0], sources[1] = sources[1], sources[0]
		}
		out = comparePMFacts(sources[0], sources[1])
		return nil, nil
	})
	return out, err
}
