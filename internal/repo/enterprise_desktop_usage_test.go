package repo

import "testing"

func TestDesktopAnalysisUsage(t *testing.T) {
	base := `"id":"receipt","model":"selected","check_id":"check","event_id":"pair","provider":"openai"`
	for _, tc := range []struct {
		raw, state, outcome string
		tokens              int64
	}{
		{`{` + base + `,"usage":{"total_tokens":0}}`, "assigned", "responded", 0},
		{`{` + base + `}`, "candidate", "responded", -1},
		{`{` + base + `,"usage":{"total_tokens":12}}`, "failed", "failed", 12},
		{`{"error":"http_401"}`, "retried", "failed", -1},
		{`{"error":"credential_unavailable"}`, "retried", "not_sent", 0},
		{`{"error":"transport_outcome_unknown"}`, "unknown", "unknown", -1},
		{`{"id":"other","event_id":"else","usage":{"total_tokens":27}}`, "assigned", "unknown", -1},
	} {
		w := CoordinationWatch{ID: "check", SourceDigest: "pair", Receipt: []byte(tc.raw), State: tc.state, ModelProvider: "openai"}
		u := desktopAnalysisUsage(w)
		if u.Outcome != tc.outcome || (u.Tokens == nil) != (tc.tokens < 0) || u.Tokens != nil && *u.Tokens != tc.tokens {
			t.Fatalf("%s: %+v", tc.raw, u)
		}
	}
}

func TestDesktopReportPreservesReportedBreakdown(t *testing.T) {
	const prefix = `{"id":"r","model":"m","check_id":"c","event_id":"e","provider":"openai","usage":`
	watch := CoordinationWatch{ID: "c", SourceDigest: "e", ModelProvider: "openai", State: "assigned"}
	watch.Receipt = []byte(prefix + `{"prompt_tokens":583,"completion_tokens":357,"total_tokens":940}}`)
	u := desktopAnalysisUsage(watch)
	if u.Input == nil || *u.Input != 583 || u.Output == nil || *u.Output != 357 || u.Tokens == nil || *u.Tokens != 940 {
		t.Fatalf("lost breakdown: %+v", u)
	}
	watch.Receipt = []byte(prefix + `{"prompt_tokens":0,"total_tokens":3}}`)
	u = desktopAnalysisUsage(watch)
	if u.Input == nil || *u.Input != 0 || u.Output != nil {
		t.Fatalf("missing field or reported zero lost: %+v", u)
	}
}
