import { fireEvent, render, screen } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import PMCoordinationChecks from "../src/PMCoordinationChecks";

function show(modelState, result = "no_conflict_in_coverage", modelResult) {
  const row = {id:"check-a",revision:3,model_result:modelResult,model_state:modelState,trigger_kind:"rule.confirm",finding:{result}};
  const api = vi.fn(async path => path.endsWith("/check-a")
    ? {...row, sources:[{id:"v2",version:2,name:"金额",body:"单位为分",scope_id:"api"}]}
    : [row]);
  render(<PMCoordinationChecks project="demo" issues={[]} api={api}
    epoch={{current:0}} initiallyOpen/>);
}

it.each(["submitted", "failed", "unknown", "invalidated"])("shows incomplete coverage for %s while retaining the review evidence", async state => {
  show(state);
  expect(await screen.findByText("检查未完成")).toBeVisible();
  expect(screen.queryByText("已查范围内一致")).toBeNull();
  fireEvent.click(screen.getByRole("button",{name:"查看两边依据"}));
  expect(await screen.findByText("来源版本 v2")).toBeVisible();
});

it("keeps the deterministic verdict for a rule-only check", async () => {
  show("");
  expect(await screen.findByText("已查范围内一致")).toBeVisible();
});

it("keeps a detected conflict visible when the model fails", async () => {
  show("failed","candidate");
  expect(await screen.findByText("发现待核对的分歧")).toBeVisible();
  expect(screen.getByText("模型检查失败")).toBeVisible();
});

it.each([
  ["insufficient_information","candidate","发现待核对的分歧"],
  ["insufficient_information","no_conflict_in_coverage","已查范围内一致"],
  ["no_conflict_in_coverage","insufficient_information","资料不足"],
  ["candidate","no_conflict_in_coverage","发现待核对的分歧"],
  ["no_conflict_in_coverage",undefined,"检查未完成"],
])("summarizes completed rule %s and model %s before expanding", async (rule, model, headline) => {
  show("completed",rule,model);
  expect(await screen.findByText(headline,{selector:"strong"})).toBeVisible();
  if (model) expect(screen.getByText(/规则检查 · .*模型复核 · /)).toBeVisible();
});

it("keeps each suggested test with its source when the model reverses the pair", async () => {
  const row = {id:"check",revision:4,model_state:"completed",model_result:"candidate",finding:{result:"candidate"}};
  const sources = [
    {id:"v1",scope_id:"api",version:1,name:"状态",body:"可返回 done"},
    {id:"v2",scope_id:"ui",version:2,name:"状态",body:"仅支持 new"},
  ];
  const model = {result:"candidate",explanation:"状态分歧",review_steps:[
    {ref:"v2",quote:"仅支持 new",action:"确认显示方案",acceptance:"传入 done 验证显示"},
    {ref:"v1",quote:"可返回 done",action:"确认状态契约",acceptance:"完成时返回 done"},
  ]};
  const api = vi.fn(async path => path.endsWith("/check") ? {...row,sources,model} : [row]);
  render(<PMCoordinationChecks project="p" issues={[{id:"api",title:"接口"},{id:"ui",title:"页面"}]} api={api} epoch={{current:0}} initiallyOpen/>);
  fireEvent.click(await screen.findByRole("button",{name:"查看两边依据"}));
  const panel = (await screen.findByText("页面负责人待核对")).closest("section");
  expect(panel).toHaveTextContent("传入 done 验证显示");
  expect(panel).not.toHaveTextContent("完成时返回 done");
  expect(panel.querySelector("blockquote")).toHaveTextContent("仅支持 new");
  expect(api.mock.calls.every(args=>args.length===1)).toBe(true);
});
