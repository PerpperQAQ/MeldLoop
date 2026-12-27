import { useEffect, useRef, useState } from "react";

import PMFixedReviews from "./PMFixedReviews";

const labels = {closed:"分歧已关闭",pending:"待接收",acknowledged:"已接收",changed:"已提交修改",validated:"验证通过",waiver_requested:"豁免待审",exempted:"已获豁免",adapting:"适配中",ready_for_review:"待组合评审",needs_recheck:"来源已变，需重新核对"};

export function ConfirmImpact({ detail, issues, revision, api, refresh }) {
  const [error,setError] = useState("");
  const [busy,setBusy] = useState(false);
  async function submit(e) {
    e.preventDefault(); const form = new FormData(e.currentTarget);
    const owners = {}, checks = {};
    for (const s of detail.sources) { owners[s.scope_id] = form.get("owner-"+s.id); checks[s.scope_id] = form.get("check-"+s.id); }
    setBusy(true);setError("");
    try { await api(`/checks/${detail.id}/decisions`,{expected_revision:revision,candidate_ref:form.get("target"),text:form.get("instruction"),owners,checks});await refresh(); }
    catch(err) {setError(err.message);} finally {setBusy(false);}
  }
  return <details><summary>确认处理决定</summary><form onSubmit={submit}>
    <label>采用的规则<select name="target">{detail.sources.map(s=><option key={s.id} value={s.id}>{issues.find(x=>x.id===s.scope_id)?.title} · {s.name} v{s.version}</option>)}</select></label>
    <label>处理要求<textarea name="instruction" required maxLength={4000}/></label>
    {detail.sources.map(s=><fieldset key={s.id}><legend>{issues.find(x=>x.id===s.scope_id)?.title}</legend>
      <label>负责人成员编号<input name={"owner-"+s.id} required/></label>
      <label>必需检查<input name={"check-"+s.id} required maxLength={128}/></label></fieldset>)}
    <button disabled={busy}>确认并分派两项任务</button></form>{error && <p role="alert">{error}</p>}</details>;
}

function ItemActions({item, me, canReview, write, busy}) {
  const own = item.owner === me;
  if (own && item.state === "pending") return <button disabled={busy} onClick={()=>write(item.id,{decision:"acknowledge"})}>接收适配任务</button>;
  const waiverReview = !own && canReview && item.state === "waiver_requested";
  if (!waiverReview && (!own || !["acknowledged","changed"].includes(item.state))) return null;
  return <>
    {!waiverReview && <form onSubmit={e=>{e.preventDefault();const data=new FormData(e.currentTarget);write(item.id,{decision:item.state==="changed"?data.get("evidenceKind"):"change",attachment:data.get("attachment")});}}>
      {item.state==="changed" && <select name="evidenceKind" aria-label="回执用途"><option value="validate">登记验证结果</option><option value="change">更新修改提交</option></select>}
      <label>验证服务签名回执<textarea name="attachment" required/></label>
      <button disabled={busy}>{item.state==="changed"?"登记验证结果":"登记代码修改"}</button></form>}
    {(waiverReview || item.state==="acknowledged") && <form onSubmit={e=>{e.preventDefault();const data=new FormData(e.currentTarget);write(item.id,{decision:waiverReview?data.get("review"):"request_waiver",text:data.get("reason")});}}>
      {waiverReview && <select name="review" aria-label="豁免裁决"><option value="reject_waiver">退回申请</option><option value="approve_waiver">同意本次豁免</option></select>}
      <label>豁免理由<input name="reason" required/></label><button disabled={busy}>{waiverReview?"提交豁免裁决":"申请本次豁免"}</button></form>}
  </>;
}

export default function PMImpactPlans({project,issue,issues,me,api,refresh,canReview,epoch,focus}) {
  const [plans,setPlans]=useState(null);
  const lastFocus=useRef(null);
  const focusTarget=useRef(null);
  const [busy,setBusy]=useState(false);
  const [error,setError]=useState("");
  useEffect(()=>{
    let live=true;const stamp=epoch.current;
    api(issue?`/issues/${issue}/impact-plans`:`/projects/${project.id}/impact-plans`).then(rows=>{if(live&&stamp===epoch.current){setPlans(rows);setError("");}}).catch(e=>{if(live){setPlans([]);setError(e.message);}});
    return ()=>{live=false;};
  },[api,issue,project.id,project.revision,epoch]);
  useEffect(()=>{
    if (!focus || lastFocus.current === focus || !plans) return;
    const target = focusTarget.current;
    if (target) {
      target.focus();
      lastFocus.current = focus;
    }
  },[focus,plans]);
  async function write(id,payload){
    setBusy(true);setError("");
    try {
      if(payload.attachment){const signed=JSON.parse(payload.attachment);payload={decision:payload.decision,evidence:signed.evidence,signature:signed.signature};}
      await api(`/impact-items/${id}`,{expected_revision:project.revision,...payload});await refresh();
    } catch(e){setError(e.message);} finally{setBusy(false);}
  }
  if(!plans)return null;
  const unavailable = focus && !plans.some(v=>v.decision.id===focus.id);
  if(!plans.length&&!error&&!unavailable)return null;
  return <section className="pm-panel pm-impact-plans" aria-label="决定落实"><h2>{issue?"本任务的适配决定":"项目适配进度"}</h2>
    {error&&<p role="alert">{error}</p>}
    {unavailable && !error && <p role="status">当前无法查看这项决定。</p>}
    {plans.map(v=><article key={v.decision.id} id={"decision-"+v.decision.id} tabIndex={-1} ref={focus?.id === v.decision.id ? focusTarget : undefined}><h3>{v.decision.instruction}</h3><p>决定 v{v.decision.revision} · {labels[v.state]}</p>
      {v.items.map(i=><section key={i.id}><strong>{issues.find(x=>x.id===i.issue_id)?.title||i.issue_id} · {labels[i.state]}</strong>
        <p>负责人 {i.owner} · 必需检查 {i.required_check}</p>{i.change_ref&&<p>修改提交 {i.change_ref}</p>}
        {i.waiver_reason&&<p>豁免申请 · {i.waiver_reason}</p>}{i.waiver_review&&<p>评审意见 · {i.waiver_review}</p>}
        {i.issue_id===issue&&v.state!=="needs_recheck"&&<ItemActions item={i} me={me} canReview={canReview} write={write} busy={busy}/>}</section>)}<PMFixedReviews key={v.decision.id} decision={v.decision} api={api} revision={project.revision} canReview={canReview} refresh={refresh}/></article>)}
  </section>;
}
