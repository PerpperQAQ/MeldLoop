import { describe, it, expect, vi } from "vitest";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import PMExecutionPanel from "../src/PMExecutionPanel";
const base = { issue_id: "issue", revision: 2, connection_id: "personal", commands: [{id:"command",subject_id:"A",text:"Preserved instruction",state:"queued",created_at:new Date().toISOString()}], execution:{id:"old",subject_id:"A",thread_id:"same-thread",state:"ready",contained:false,checkpoint_available:false,turns:[]} };
const props = (api, caps = ["history.read","task.execute","task.stop"]) => ({ issue:"issue",me:{id:"B"},api,capabilities:caps,connections:[{id:"personal",name:"Current personal connection"}],permissionEpoch:{current:0} });
describe("persistent execution panel", () => {
 it("blocks new work when local containment leaves the provider result unknown", async () => {
  const stopped={...base,commands:[{...base.commands[0],state:"running"}],execution:{...base.execution,contained:true,checkpoint_available:true,state:"contained",unknown:true,failure_code:"BATCH_PROVIDER_RESULT_UNKNOWN"}};
  const api=vi.fn().mockResolvedValue(stopped);render(<PMExecutionPanel {...props(api)} />);
  expect(await screen.findByText(/本地执行已停止，但模型响应尚未确认/)).toBeTruthy();
  expect(screen.getByRole("button",{name:"接手并发送"})).toBeDisabled();
  expect(screen.getByRole("button",{name:"查回原执行"})).toBeEnabled();
  expect(api.mock.calls.every((call)=>call.length===1)).toBe(true);
 });
 it("explains an unavailable checkpoint and keeps the denied instruction visible", async () => {
  const task = {...base, commands:[{...base.commands[0], state:"denied", failure_code:"RESUME_CHECKPOINT_UNAVAILABLE"}]};
  render(<PMExecutionPanel {...props(vi.fn().mockResolvedValue(task))} />);
  expect(await screen.findByText("无法恢复原会话")).toBeTruthy();
  expect(screen.getByText(/原会话的恢复文件缺失或已变化/)).toBeTruthy();
  expect(screen.queryByText("权限检查未通过")).toBeNull();
 });
 it("reads existing queue without submitting and prevents takeover before stop", async () => {
  const api=vi.fn().mockResolvedValue(base);render(<PMExecutionPanel {...props(api)} />);
  expect(await screen.findByText("Preserved instruction")).toBeTruthy();
  expect(screen.getByRole("button",{name:"接手并发送"})).toBeDisabled();
  expect(api.mock.calls.every((call)=>call.length===1)).toBe(true);
 });
 it("does not reveal an inflight history response after permission revocation", async () => {
  let resolve;const api=vi.fn(()=>new Promise((r)=>{resolve=r}));const p=props(api);
  const view=render(<PMExecutionPanel {...p} />);await waitFor(()=>expect(api).toHaveBeenCalled());
  p.permissionEpoch.current++;view.rerender(<PMExecutionPanel {...p} capabilities={["task.execute"]} />);
  await act(async()=>{resolve(base)});
  expect(screen.queryByText("Preserved instruction")).toBeNull();
  expect(screen.getByText(/请先获准加入完整历史/)).toBeTruthy();
 });
 it("cancels a waiting instruction with its observed task revision", async () => {
  const user=userEvent.setup();const api=vi.fn().mockResolvedValue(base);render(<PMExecutionPanel {...props(api)} />);
  await user.click(await screen.findByRole("button",{name:"取消排队"}));
  expect(api).toHaveBeenCalledWith("/issues/issue/execution-commands/command/cancel",{expected_task_revision:2});
 });
});
