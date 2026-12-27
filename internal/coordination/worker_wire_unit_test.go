package coordination

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

type wireContractTransport func(*http.Request) (*http.Response, error)

func (f wireContractTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLFP07WorkerWireContractInput(t *testing.T) {
	sources := []domain.PMRuleVersion{{ID: "left", Name: "duration", Version: 1, Body: `{"role":"producer","wire_unit":"seconds"}`}, {ID: "right", Name: "duration", Version: 1, Body: `{"role":"consumer","wire_unit":"minutes"}`}}
	worker := Worker{client: &http.Client{Transport: wireContractTransport(func(r *http.Request) (*http.Response, error) {
		var body struct {
			Messages []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if len(body.Messages) != 2 || body.Messages[0].Role != "system" || !strings.Contains(body.Messages[0].Content, "wire_unit") || body.Messages[1].Role != "user" {
			t.Fatal("missing protocol instructions")
		}
		var rows []evidence
		if err := json.Unmarshal([]byte(body.Messages[1].Content), &rows); err != nil || len(rows) != 2 {
			t.Fatal("unexpected evidence")
		}
		for i, row := range rows {
			if row.Text != sources[i].Body || row.Ref != sources[i].ID {
				t.Fatal("modified source")
			}
		}
		// Inject an abstention to check that the original model answer stays inspectable.
		msg := `{"result":"insufficient_information","refs":["left","right"],"explanation":"fixture abstention"}`
		p, _ := json.Marshal(map[string]any{"id": "offline", "choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]string{"content": msg}}}})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(p))), Header: make(http.Header)}, nil
	})}}
	check := repo.PMCheckView{PMCoordinationCheck: domain.PMCoordinationCheck{ID: "fixture", LeftRef: "left", RightRef: "right"}, Sources: sources}
	state, _, raw := worker.analyze(context.Background(), &check)
	var result conclusion
	if state != "completed" || json.Unmarshal([]byte(raw), &result) != nil || result.Result != "insufficient_information" {
		t.Fatal("worker replaced the model conclusion")
	}
}
