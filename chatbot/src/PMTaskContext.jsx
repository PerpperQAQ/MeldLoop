import { useEffect, useState } from "react";

const missingLabels = {
  acceptance: "验收条件", effective_rules: "已确认的规则",
  base_commit: "仓库基准提交", dependency_unavailable: "部分依赖暂不可读",
};

export default function PMTaskContext({ issue, project, issues, api, caps, refresh, onPlan, epoch }) {
  const [open, setOpen] = useState(false);
  const [view, setView] = useState(null);
  const [candidates, setCandidates] = useState([]);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [version, setVersion] = useState(0);
  const decide = caps.includes("rule.decide");

  useEffect(() => {
    if (!open) return;
    let live = true;
    const stamp = epoch.current;
    const reads = [api(`/issues/${issue}/context`), decide ? api(`/issues/${issue}/rule-candidates`) : []];
    Promise.all(reads).then(([plan, rules]) => {
      if (live && stamp === epoch.current) {
        setView(plan); setCandidates(rules || []); setError("");
      }
    }).catch(e => { if (live) { setView(null); setCandidates([]); setError(e.message); } });
    return () => { live = false; };
  }, [api, decide, epoch, issue, open, project.revision, version]);

  async function write(route, data, bind = false) {
    const stamp = epoch.current;
    setBusy(true); setError(""); onPlan(null);
    try {
      const op = await api(route, { expected_revision: project.revision, ...data });
      if (bind) {
        const plan = await api(`/issues/${issue}/contexts/${op.result_id}`);
        if (stamp === epoch.current) onPlan(plan);
      }
      await refresh();
      setVersion(v => v + 1);
    } catch (e) { setError(e.message); }
    finally { setBusy(false); }
  }

  const input = view?.input;
  return <details className="pm-panel" onToggle={event => setOpen(event.currentTarget.open)}>
    <summary>任务资料包</summary>
    {error && <p role="alert">{error}</p>}
    {open && input && <>
      <p>{input.goal}</p>
      <p>验收条件 · {input.acceptance || "待补充"}</p>
      {input.rule_versions.map(rule => <p key={rule.id}><strong>{rule.name} · v{rule.version}</strong>（{rule.scope_id === issue ? "本任务" : "全项目"}）<br/>{rule.body}</p>)}
      {input.source_refs.map(ref => <p key={ref.issue_id}>依赖任务 · {ref.title}</p>)}
      {input.base_commit && <p>基准提交 · <code>{input.base_commit.slice(0,12)}</code></p>}
      {input.missing.length > 0 && <p>缺项 · {input.missing.map(k => missingLabels[k] || k).join("、")}</p>}
      {caps.includes("task.execute") && <button disabled={busy} onClick={() => write(`/issues/${issue}/contexts`,{},true)}>为下一条指令选用此版本</button>}
      {caps.includes("task.create") && <form key={view.input_hash} onSubmit={event => {
        event.preventDefault(); const data = new FormData(event.currentTarget);
        write(`/issues/${issue}/brief`,{acceptance:data.get("acceptance"),source_refs:data.getAll("dependency")});
      }}>
        <label>任务验收条件<textarea name="acceptance" defaultValue={input.acceptance} maxLength={4000}/></label>
        <fieldset><legend>依赖任务</legend>{issues.filter(x => x.id !== issue).map(x => <label key={x.id}>
          <input type="checkbox" name="dependency" value={x.id} defaultChecked={input.source_refs.some(s => s.issue_id === x.id)}/>{x.title}
        </label>)}</fieldset>
        <button disabled={busy || input.missing.includes("dependency_unavailable")}>保存任务要求</button>
      </form>}
      {decide && <>
        <form onSubmit={event => {
          event.preventDefault(); const data = new FormData(event.currentTarget);
          write(`/projects/${project.id}/rules`,Object.fromEntries(data));
        }}>
          <label>规则名<input name="name" required maxLength={128}/></label>
          <label>规则内容<textarea name="text" required maxLength={4000}/></label>
          <label>适用范围<select name="resource"><option value={issue}>本任务</option><option value={project.id}>全项目</option></select></label>
          <button disabled={busy}>提出规则版本</button>
        </form>
        {candidates.map(rule => <article key={rule.id}><p>{rule.name} · v{rule.version}（{rule.scope_id === issue ? "本任务" : "全项目"}）<br/>{rule.body}</p>
          <button disabled={busy} onClick={() => write(`/rules/${rule.id}/confirm`,{candidate_ref:rule.id})}>确认此版本生效</button>
        </article>)}
      </>}
    </>}
  </details>;
}
