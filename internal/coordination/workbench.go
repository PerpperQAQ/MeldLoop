package coordination

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

// Watches are single-use. Resolve the reviewer's current credential at claim time.
type WorkbenchWorker struct {
	store     *repo.Store
	transport http.RoundTripper
}

func NewWorkbenchWorker(store *repo.Store) *WorkbenchWorker { return &WorkbenchWorker{store: store} }
func (wkr *WorkbenchWorker) Run(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	var lastSweep time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if time.Since(lastSweep) >= time.Minute {
			if err := wkr.store.WorkbenchCoordination.ExpireInterrupted(); err != nil {
				log.Print("project coordination recovery check failed")
			}
			lastSweep = time.Now()
		}
		if err := wkr.poll(ctx); err != nil {
			log.Print("project coordination poll failed")
		}
	}
}
func (wkr *WorkbenchWorker) poll(ctx context.Context) error {
	r := wkr.store.WorkbenchCoordination
	projects, err := r.ArmedProjects()
	if err != nil {
		return err
	}
	for _, p := range projects {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		w, err := r.Claim(p)
		if err != nil {
			return err
		}
		if w == nil {
			continue
		}
		state, receipt, result := wkr.analyze(ctx, w)
		if err := r.Finish(w, state, receipt, result); err != nil {
			return err
		}
	}
	return nil
}
func (wkr *WorkbenchWorker) analyze(ctx context.Context, w *repo.CoordinationWatch) (string, json.RawMessage, json.RawMessage) {
	// Existing watches were authorized for the old project connection. Let their
	// reviewer explicitly retry before billing a personal key for the first time.
	if !w.PersonalCredential {
		return "failed", json.RawMessage(`{"error":"credential_unavailable"}`), nil
	}
	route := domain.CoordinationRoute{Provider: w.ModelProvider, Model: w.RequestedModel}
	if route == (domain.CoordinationRoute{}) {
		route = domain.LegacyCoordinationRoute()
	}
	key, err := wkr.store.UsersRepo.CoordinationKey(w.Reviewer, route)
	if errors.Is(err, repo.ErrCoordRouteChanged) {
		return "failed", json.RawMessage(`{"error":"route_changed"}`), nil
	}
	if err != nil {
		return "failed", json.RawMessage(`{"error":"credential_unavailable"}`), nil
	}
	var sources []repo.CoordinationSource
	if json.Unmarshal(w.Sources, &sources) != nil || len(sources) != 2 {
		return "failed", nil, nil
	}
	rows := make([]evidence, 0, 2)
	for _, s := range sources {
		rows = append(rows, evidence{s.Ref, s.Title, uint64(s.UpdatedAt.UnixMilli()), s.Text})
	}
	worker := Worker{key: key, client: &http.Client{Transport: wkr.transport, Timeout: 60 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect refused") }}}
	focus := map[string]string{"rule_conflict": "本次只核对两项任务对同一业务事实的已确认规则是否矛盾。", "interface_incompatible": "本次只核对两项任务间接口的输入输出契约是否兼容。"}[w.ReviewFocus]
	state, receipt, raw := worker.compare(ctx, route, w.ID, w.SourceDigest, rows, focus+" 对工作台的任务要求，比较双方约定对同一种业务操作的约束。若为 candidate，请另给出 instruction（建议统一的处理方向）和 tasks（按输入两项来源原始顺序，各一项，含 title 和可验证的 acceptance）。这些只是建议，不得指定人员或执行操作。")
	if !json.Valid([]byte(receipt)) {
		reason, _ := json.Marshal(map[string]string{"error": receipt})
		receipt = string(reason)
	}
	if state != "completed" {
		// A failed call has no model result. Store SQL NULL, not an empty JSON document.
		return state, []byte(receipt), nil
	}
	var out conclusion
	if json.Unmarshal([]byte(raw), &out) != nil {
		return "failed", []byte(receipt), nil
	}
	return out.Result, []byte(receipt), []byte(raw)
}
