package httpapi

import (
	"agentflow/internal/repo"
	"bytes"
	"encoding/json"
	"testing"
)

func TestLFP05ReviewBaselineAndSourceRevocation(t *testing.T) {
	f := newPMFixture(t)
	other := f.mutation("A", "/projects/"+f.project+"/issues", map[string]any{"title": "PRIVATE_DEPENDENCY"}, 200, "").ResultID
	f.mutation("A", "/issues/"+f.issue+"/brief", map[string]any{"source_refs": []string{other}}, 200, "")
	freeze := func() string {
		id := f.mutation("A", "/issues/"+f.issue+"/contexts", map[string]any{}, 200, "").ResultID
		return "/issues/" + f.issue + "/contexts/" + id + "/rule-baseline"
	}
	read := func(actor, path string) repo.PMRuleBaseline {
		var response struct{ Data repo.PMRuleBaseline }
		if err := json.Unmarshal(f.get(actor, path, 200), &response); err != nil {
			t.Fatal(err)
		}
		return response.Data
	}
	if r := read("A", freeze()); r.Result != "insufficient_information" {
		t.Fatal(r)
	}
	v1 := rule04(f, f.issue, "支付时限 15 分钟")
	confirm04(f, v1)
	path := freeze()
	v2 := rule04(f, f.issue, "支付时限 30 分钟")
	if r := read("A", path); r.Result != "no_conflict_in_coverage" {
		t.Fatal(r)
	}
	confirm04(f, v2)
	if r := read("A", path); r.Result != "candidate" || len(r.Rules) != 1 || r.Rules[0].BaselineID != v1 || r.Rules[0].EffectiveID != v2 {
		t.Fatal(r)
	}
	f.grant("A", "B", f.issue, "task.read")
	grant := f.grant("A", "B", other, "task.read")
	f.get("B", path, 404)
	f.grant("A", "B", f.project, "coordination.review")
	read("B", path)
	f.mutation("A", "/grants/"+grant.ResultID+"/revoke", map[string]any{}, 200, "")
	raw := f.get("B", path, 404)
	if bytes.Contains(raw, []byte(v1)) || bytes.Contains(raw, []byte(v2)) || bytes.Contains(raw, []byte("candidate")) {
		t.Fatal("revoked source leaked")
	}
}

func TestLFP05CompareConfirmedSources(t *testing.T) {
	f := newPMFixture(t)
	other := f.mutation("A", "/projects/"+f.project+"/issues", map[string]any{"title": "WEB"}, 200, "").ResultID
	fact := func(issue, body string) string { id := rule04(f, issue, body); confirm04(f, id); return id }
	base := `"format":"coord-fact-v1","object":"booking","field":"status","window":"v1","domain":"reservation",`
	makeEnum := func(issue, role, values string) string {
		return fact(issue, "{"+base+`"kind":"wire_enum","exhaustive":true,"role":"`+role+`","values":`+values+"}")
	}
	left := makeEnum(f.issue, "producer", `["pending","paid"]`)
	right := makeEnum(other, "consumer", `["pending","paid","expired"]`)
	url := func(a, b string) string {
		return "/projects/" + f.project + "/coordination/compare?left=" + a + "&right=" + b
	}
	check := func(a, b, result string) repo.PMComparedSources {
		var res struct{ Data repo.PMComparedSources }
		if err := json.Unmarshal(f.get("A", url(a, b), 200), &res); err != nil || res.Data.Result != result || res.Data.References != [2]string{a, b} {
			t.Fatal(res, err)
		}
		return res.Data
	}
	check(left, right, "no_conflict_in_coverage")
	check(right, left, "no_conflict_in_coverage")
	short := makeEnum(other, "consumer", `["pending"]`)
	if r := check(left, short, "candidate"); len(r.Unsupported) != 1 || r.Unsupported[0] != "paid" {
		t.Fatal(r)
	}
	f.get("A", url(left, right), 404)
	f.grant("A", "B", f.project, "coordination.review")
	f.grant("A", "B", f.issue, "task.read")
	grant := f.grant("A", "B", other, "task.read")
	f.get("B", url(left, short), 200)
	f.mutation("A", "/grants/"+grant.ResultID+"/revoke", map[string]any{}, 200, "")
	if leaked := f.get("B", url(left, short), 404); bytes.Contains(leaked, []byte("paid")) {
		t.Fatal("revoked source exposed")
	}
	tier := func(issue, member string) string {
		return fact(issue, "{"+base+`"kind":"scoped_rule","single_valued_dimension":"membership_tier","member":"`+member+`"}`)
	}
	a, b := tier(f.issue, "standard"), tier(other, "gold")
	check(a, b, "no_conflict_in_coverage")
	prose := fact(other, "适用人群未登记")
	check(a, prose, "insufficient_information")
}
