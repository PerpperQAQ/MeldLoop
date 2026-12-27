package repo

import (
	"agentflow/internal/domain"
	"testing"
)

func TestPMCheckSummaryUsesCompletedMatchedEvidence(t *testing.T) {
	row := domain.PMCoordinationCheck{
		LeftRef: "a", RightRef: "b", ModelState: "completed", Comparison: `{"result":"insufficient_information"}`,
		ModelOutput: `{"result":"candidate","refs":["b","a"],"explanation":"different units"}`,
	}
	check := func(want string) {
		t.Helper()
		view, err := (&PMRepo{}).checkView(row, false)
		if err != nil || view.ModelResult != want || view.Model != nil || view.Sources != nil || view.Usage != nil {
			t.Fatalf("unexpected list projection: %+v, %v", view, err)
		}
	}
	check("candidate")
	row.ModelState = "invalidated"
	check("")
	row.ModelState = "completed"
	row.LeftRef = "new-version"
	check("")
	row.ModelOutput = "invalid"
	check("")
}
