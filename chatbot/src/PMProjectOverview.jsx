import HarnessIcon from "./HarnessIcon";
import PMHandoffBrief from "./PMHandoffBrief";
import PMAcceptTask from "./PMAcceptTask";
import { useEffect, useState } from "react";
import "./pm-overview.css";

const nextAction = {pending: "接收适配任务", acknowledged: "登记代码修改", changed: "登记验证结果"};
const statusName = {todo: "待开始", open: "待开始", backlog: "待安排", in_progress: "进行中", done: "已完成", closed: "已关闭"};
const units = {seconds: "秒", minutes: "分钟"};

function validTask(t) {
  return t && typeof t.id === "string" && typeof t.title === "string" && typeof t.status === "string";
}

function validAction(a) {
  return a && typeof a.id === "string" && typeof a.instruction === "string" && Object.hasOwn(nextAction, a.state) && validTask(a.task);
}

function validSource(s) {
  return s && ["task", "name", "body", "ref"].every(key => typeof s[key] === "string") && Number.isInteger(s.version);
}

function ruleText(body) {
  try {
    const fact = JSON.parse(body);
    if (fact.format === "coord-fact-v1" && fact.kind === "wire_unit" && units[fact.wire_unit]) {
      const role = {producer: "输出", consumer: "读取"}[fact.role];
      if (role) return (fact.field === "duration" ? "时长" : fact.field) + "按" + units[fact.wire_unit] + role + "。";
    }
  } catch { /* Free-text rules are displayed verbatim. */ }
  return body;
}

export default function PMProjectOverview({project, api, openTask, openDecision, refreshKey, assignmentsOnly = false, inboxFirst = false, renderInbox}) {
  const [expanded, setExpanded] = useState("");
  const [snapshot, setSnapshot] = useState(null);
  const [detail, setDetail] = useState(null);
  const [failure, setFailure] = useState("");
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    let active = true;
    let timer;
    async function load() {
      const path = "/projects/" + project + "/overview";
      try {
        const data = await api(path);
        if (!active) return;
        if (!Array.isArray(data?.actions) || !data.actions.every(validAction) ||
            !Array.isArray(data.tasks) || !data.tasks.every(validTask)) throw new Error("项目概览数据不完整，请重新加载。");
        setSnapshot(data);
        setFailure("");
        if (expanded && data.actions.some(a => a.id === expanded)) {
          const result = await api(path + "/items/" + expanded);
          if (!validAction(result?.action) || result.action.id !== expanded ||
              !Array.isArray(result.sources) || result.sources.length !== 2 || !result.sources.every(validSource) ||
              (result.check && (typeof result.check.id !== "string" || !Number.isInteger(result.check.revision)))) {
            throw new Error("来源记录不完整，请重新加载。");
          }
          if (active) setDetail(result);
        } else if (expanded) {
          setDetail(null);
          setExpanded("");
        }
      } catch (e) {
        if (active) {
          setSnapshot(null);
          setDetail(null);
          setFailure(e.message);
        }
      } finally {
        if (active) timer = window.setTimeout(load, 2500);
      }
    }
    load();
    return () => { active = false; window.clearTimeout(timer); };
  }, [api, project, expanded, attempt, refreshKey]);
  function toggle(id) {
    setDetail(null);
    setExpanded(expanded === id ? "" : id);
  }
  if (failure) return <section className="ov-empty" role="alert">{failure} <button onClick={() => setAttempt(n => n + 1)}>重新加载</button></section>;
  if (!snapshot) return <p role="status">正在读取项目概览…</p>;
  return <div className="ov-content">
    {inboxFirst && renderInbox?.(snapshot)}
    {snapshot.handoffs?.length > 0 && <section aria-labelledby="ov-handoffs">
      <div className="ov-heading"><h2 id="ov-handoffs">我的接手任务</h2><span>{snapshot.handoffs.length} 项</span></div>
      {snapshot.handoffs.map(task=><PMHandoffBrief key={task.id} issue={task.id} title={task.title} api={api}
        revision={snapshot.revision} openTask={openTask} openDecision={openDecision}/>)}
    </section>}
    <section aria-labelledby="ov-work">
      <div className="ov-heading"><h2 id="ov-work">待我处理</h2><span>{snapshot.actions.length} 项</span></div>
      {snapshot.actions.length === 0 && <p className="ov-empty pm-clear"><HarnessIcon name="check" size={18} interactive={false}/>当前没有需要你处理的任务。</p>}
      {snapshot.actions.map(a => <article className="ov-card" key={a.id}>
        <div className="ov-context"><span className="ov-dot" aria-hidden="true"/>{a.task.title}</div>
        <h3>{a.state === "pending" ? "待你接收" : nextAction[a.state]}</h3>
        <p className="ov-instruction">{a.instruction}</p>
        <div className="ov-actions">
          {a.state === "pending" && <PMAcceptTask api={api} item={a.id} revision={snapshot.revision} reload={() => setAttempt(n => n + 1)}/>}
          <button className={a.state === "pending" ? undefined : "ov-primary"} onClick={() => openTask(a.task.id)}>打开任务 <span aria-hidden="true">↗</span></button>
          <button aria-expanded={expanded === a.id} aria-controls={"source-" + a.id} onClick={() => toggle(a.id)}>{expanded === a.id ? "收起依据" : "查看双方依据"}</button>
        </div>
        {expanded === a.id && <section className="ov-evidence" id={"source-" + a.id} aria-label="双方依据">
          {detail?.action.id !== a.id ? <p role="status">正在核对来源权限…</p> : detail.sources.map(s =>
            <div key={s.ref}><div className="ov-source-title"><strong>{s.task}</strong><small>版本 {s.version}</small></div>
              <p>{s.name} · {ruleText(s.body)}</p>
              <details><summary>规则原文</summary><pre>{s.body}</pre><small>来源编号 {s.ref}</small></details>
            </div>)}
          {detail?.action.id === a.id && detail.check && <details className="ov-check">
            <summary>关联检查记录</summary><small>检查版本 {detail.check.revision} · 记录编号 {detail.check.id}</small>
          </details>}
        </section>}
      </article>)}
    </section>
    {!inboxFirst && renderInbox?.(snapshot)}
    {!assignmentsOnly && <section aria-labelledby="ov-tasks">
      <div className="ov-heading"><h2 id="ov-tasks">项目任务</h2><span>{snapshot.tasks.length} 项可查看</span></div>
      <nav className="ov-tasks" aria-label="任务">{snapshot.tasks.map(t =>
        <button key={t.id} onClick={() => openTask(t.id)}><strong><HarnessIcon name="form" size={17}/>{t.title}</strong><small className="pm-task-state">{statusName[t.status] || t.status}</small><HarnessIcon name="chevron-right" size={14}/></button>)}</nav>
      {!snapshot.tasks.length && <p className="ov-empty">当前没有可查看的任务。</p>}
    </section>}
  </div>;
}
