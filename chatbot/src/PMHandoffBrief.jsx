import contractSummary from "./contractSummary";
import PMAcceptTask from "./PMAcceptTask";
import {useEffect, useState} from "react";

const steps = {pending:"接收适配任务", acknowledged:"登记代码修改", changed:"登记验证结果", validated:"等待组合评审", exempted:"查看豁免记录", waiver_requested:"等待豁免评审"};
const missing = {acceptance:"验收条件", effective_rules:"有效规则", base_commit:"基准提交", dependency_unavailable:"可读的依赖资料"};
const reviewStates = {failed:"检查失败",unknown:"检查结果未知",incomplete:"必需检查不完整",stale:"依据已过期",passed:"检查通过",unavailable:"评审证据暂不可读",superseded:"已被替代"};

function nextStep(d) {
  if (d.state==="needs_recheck") return "核对变更后的双方依据";
  if (d.bundle_state==="failed") return "查看失败检查并修正代码";
  if (d.bundle_state==="unknown" || d.bundle_state==="incomplete") return "补齐固定版本的检查回执";
  if (d.state==="closed") return "查看已关闭的评审记录";
  return steps[d.item.state] || "核对任务状态";
}

export default function PMHandoffBrief({issue, title, api, me, canExecute, openTask, openDecision, revision}) {
  const [reloadKey,setReloadKey] = useState(0);
  const link = new URLSearchParams(location.search);
  const autoOpen = !title && link.get("brief")==="1" && link.get("issue")===issue;
  const [open,setOpen] = useState(autoOpen);
  const [brief,setBrief] = useState(null);
  const [error,setError] = useState("");
  useEffect(() => {
    if (!open) return;
    let active = true, timer;
    async function load() {
      try {
        const next = await api("/issues/"+issue+"/handoff-brief");
        if (active) {setBrief(next); setError("");}
      } catch (e) {
        if (active) {setBrief(null); setError(e.message);}
      } finally {
        if (active) timer = window.setTimeout(load,2500);
      }
    }
    load();
    return () => {active=false; window.clearTimeout(timer);};
  }, [api,issue,open,revision,reloadKey]);
  return <details className="pm-panel" open={open} onToggle={e=>{
    if(e.target!==e.currentTarget)return;
    if(e.currentTarget.open!==open){setBrief(null); setError(""); setOpen(e.currentTarget.open);}
  }}>
    <summary>{title ? title+" · 接手简报" : "接手简报"}</summary>
    {open && (error ? <p role="alert">{error}</p> : !brief ? <p role="status">正在按你的权限读取任务资料…</p> : <>
      <h3>{brief.input.goal}</h3>
      {brief.input.acceptance && <p>验收条件 · {brief.input.acceptance}</p>}
      {brief.input.base_commit && <p>基准提交 · <code>{brief.input.base_commit}</code></p>}
      {!!brief.input.missing.length && <p>待补资料 · {brief.input.missing.map(key=>missing[key] || key).join("、")}</p>}
      {brief.input.rule_versions.map(rule=>{
        const summary = contractSummary(rule.body);
        return <details key={rule.id}><summary>{rule.name} · v{rule.version}</summary>
          <p>{summary || rule.body}</p>
          {summary && <details><summary>查看登记原文</summary><pre className="pm-output">{rule.body}</pre></details>}
          <small>来源编号 {rule.id}</small>
        </details>;
      })}
      {brief.input.source_refs.map(s=><button key={s.issue_id} onClick={()=>openTask(s.issue_id)}>打开依赖任务 · {s.title}</button>)}
      {!brief.decisions.length && <p>下一步 · {brief.input.acceptance ? "按验收条件核对任务成果：" + brief.input.acceptance : "向负责人确认本任务的验收条件。"}</p>}
      {brief.decisions.map(d=><article key={d.decision}>
        <h4>{d.instruction}</h4>
        <p>下一步 · {nextStep(d)}</p>
        {canExecute && d.item.owner === me && d.item.state === "pending" && d.state !== "needs_recheck" &&
          <PMAcceptTask api={api} item={d.item.id} revision={brief.revision} reload={() => setReloadKey(n => n + 1)}/>}
        <p>{d.item.owner===me && canExecute ? "我负责" : "负责成员 "+d.item.owner.slice(0,8)} · 必需检查 {d.item.required_check}</p>
        {d.item.change_ref && <p>已登记的修改 · <code>{d.item.change_ref}</code></p>}
        {d.bundle_state && <p>固定版本 · {reviewStates[d.bundle_state] || d.bundle_state}</p>}
        {d.checks.map(c=><p key={c.name}>{c.name} · {c.state==="failed"?"失败":"结果未知"}</p>)}
        <button type="button" onClick={()=>openDecision(issue,d.decision)}>查看决定 v{d.revision} 与任务回执</button>
      </article>)}
    </>)}
  </details>;
}
