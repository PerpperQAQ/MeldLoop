package coordination

import "testing"

func TestMemberReviewStepsBindBothQuotations(t *testing.T) {
	rows := []evidence{{Ref: "api-v2", Text: "发送状态为 new 或 done。"}, {Ref: "ui-v4", Text: "页面识别 new。"}}
	api := reviewStep{Ref: "api-v2", Quote: "new 或 done", Action: "核对可返回的状态", Acceptance: "请求完成后应返回 done"}
	ui := reviewStep{Ref: "ui-v4", Quote: "页面识别 new", Action: "核对其他状态的显示方式", Acceptance: "传入 done 检查显示结果"}
	if !boundReviewSteps([]reviewStep{ui, api}, rows) {
		t.Fatal("reversed proposals should bind by source")
	}
	for _, invalid := range []reviewStep{
		{Ref: "old", Quote: api.Quote, Action: api.Action, Acceptance: api.Acceptance},
		{Ref: api.Ref, Quote: ui.Quote, Action: api.Action, Acceptance: api.Acceptance},
		{Ref: api.Ref, Quote: " ", Action: api.Action, Acceptance: api.Acceptance},
		{Ref: api.Ref, Quote: api.Quote, Action: api.Action},
		ui,
	} {
		if boundReviewSteps([]reviewStep{invalid, ui}, rows) {
			t.Fatal("accepted unbound review", invalid)
		}
	}
	if boundReviewSteps([]reviewStep{api}, rows) {
		t.Fatal("accepted a partial pair")
	}
}
