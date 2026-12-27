package repo

import (
	"encoding/json"
	"testing"

	"agentflow/internal/domain"
)

func TestLFP07WireUnitContractSemantics(t *testing.T) {
	type fact struct{ unit, domain, role string }
	rule := func(id string, f fact) domain.PMRuleVersion {
		b, err := json.Marshal(map[string]string{"format": "coord-fact-v1", "kind": "wire_unit", "object": "booking", "field": "duration", "window": "v1", "domain": f.domain, "role": f.role, "wire_unit": f.unit})
		if err != nil {
			t.Fatal(err)
		}
		return domain.PMRuleVersion{ID: id, Body: string(b)}
	}
	producer := fact{"seconds", "booking", "producer"}
	cases := []struct {
		name     string
		consumer fact
		want     string
	}{
		{"different wire units", fact{"minutes", "booking", "consumer"}, "candidate"},
		{"same wire units", fact{"seconds", "booking", "consumer"}, "no_conflict_in_coverage"},
		{"missing unit", fact{"", "booking", "consumer"}, "insufficient_information"},
		{"different scope", fact{"minutes", "shipping", "consumer"}, "insufficient_information"},
		{"no receiving party", fact{"minutes", "booking", "producer"}, "insufficient_information"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, b := rule("a", producer), rule("b", tc.consumer)
			for _, pair := range [][2]domain.PMRuleVersion{{a, b}, {b, a}} {
				got := comparePMFacts(pair[0], pair[1])
				if got.Result != tc.want || got.References != [2]string{pair[0].ID, pair[1].ID} {
					t.Fatalf("%+v", got)
				}
			}
		})
	}
}
