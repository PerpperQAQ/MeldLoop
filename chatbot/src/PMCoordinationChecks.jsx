import contractSummary from "./contractSummary";
import { useEffect, useState } from "react";

import HarnessIcon from "./HarnessIcon";
import { ConfirmImpact } from "./PMImpactPlans";

const results = { candidate:"发现待核对的分歧", no_conflict_in_coverage:"已查范围内一致", insufficient_information:"资料不足" };
const states = { completed:"模型已返回", submitted:"已提交，等候回执", failed:"模型检查失败", unknown:"模型结果未知", invalidated:"来源或授权已变化" };

function FindingTitle({ row }) {
  const rule = row.finding.result;
  const model = row.model_state === "completed" ? row.model_result : undefined;
  const result = rule === "candidate" ? rule : model || rule;
  const incomplete = result === "no_conflict_in_coverage" && row.model_state && !model;
  return <div className="pm-finding-title">
    <span className="pm-finding-icon" data-result={incomplete ? "insufficient_information" : result}>
      <HarnessIcon name={result === "candidate" ? "branch" : "review"} size={19}/>
    </span>
    <div>
      <strong>{incomplete ? "检查未完成" : results[result]}</strong>
      <small>{row.trigger_kind === "rule.confirm" ? "规则版本生效" : "任务要求已保存"} · 项目修订 {row.revision}</small>
    </div>
  </div>;
}

function Source({ source, issues, step }) {
  const summary = contractSummary(source.body);
  const task = issues.find(x => x.id === source.scope_id);
  return <section><h4>{task?.title || source.scope_id} · {source.name} · v{source.version}</h4>
    {summary ? <><p>{summary}</p><details><summary>查看登记原文</summary><p className="pm-output">{source.body}</p></details></> : <p className="pm-output">{source.body}</p>}
    <small>来源版本 {source.id}</small>
    {step && <div className="pm-review-step">
      <h5>{task?.title ? `${task.title}负责人待核对` : "本任务负责人待核对"}</h5>
      <p>{step.action}</p>
      <p><b>建议测试</b> · {step.acceptance}</p>
      <blockquote>{step.quote}</blockquote>
    </div>}
  </section>;
}

export default function PMCoordinationChecks({ issue, project, issues, api, revision, epoch, canDecide, onDecision, initiallyOpen = false }) {
  const [open, setOpen] = useState(initiallyOpen);
  const [items, setItems] = useState(null);
  const [selected, setSelected] = useState("");
  const [detail, setDetail] = useState(null);
  const [error, setError] = useState("");
  const [refresh, setRefresh] = useState(0);
  useEffect(() => {
    if (!open) return;
    let live = true;
    const stamp = epoch.current;
    const base = project ? `/projects/${project}/checks` : `/issues/${issue}/checks`;
    let timer;
    setDetail(null);
    async function read(){
      try {
        const list=await api(base);
        const visible=selected && list.some(row=>row.id===selected);
        const view=visible ? await api(base+"/"+selected) : null;
        if(live && stamp===epoch.current){setItems(list);setDetail(view);setError("");}
      } catch(e){if(live){setItems([]);setDetail(null);setError(e.message);}}
      finally {if(live) timer=window.setTimeout(read,2500);}
    }
    read();
    return ()=>{live=false;window.clearTimeout(timer);};
  }, [api,issue,project,open,selected,epoch,revision,refresh]);
  return <details className="pm-panel pm-check-records" open={open} onToggle={e => {
    if(e.target!==e.currentTarget)return;
    setOpen(e.currentTarget.open);
    if (!e.currentTarget.open) { setSelected(""); setDetail(null); setItems(null); }
  }}>
    <summary><HarnessIcon name="branch" size={17}/>变更检查记录</summary>
    {open && <>
      <button className="pm-check-refresh" aria-label="刷新记录" title="刷新记录" onClick={() => setRefresh(v => v + 1)}><HarnessIcon name="refresh" size={15}/></button>
      {error && <p role="alert">{error}</p>}
      {items?.length === 0 && <p>暂无可查看的双来源检查。</p>}
      {items?.map(row => <article className="pm-finding" key={row.id}>
        <FindingTitle row={row}/>
        <p>{row.model_state === "completed" && row.model_result
          ? `规则检查 · ${results[row.finding.result]} / 模型复核 · ${results[row.model_result]}`
          : row.model_state ? states[row.model_state] : "规则检查 · 本条没有模型分析回执"}</p>
        <button aria-expanded={selected===row.id} onClick={() => setSelected(selected===row.id ? "" : row.id)}>{selected===row.id ? "收起两边依据" : "查看两边依据"}<HarnessIcon name={selected===row.id ? "chevron-down" : "chevron-right"} size={13}/></button>
        {detail?.id === row.id && <>
          {detail.finding.unsupported_values?.length > 0 && <p>消费方尚未接收的取值 · {detail.finding.unsupported_values.join("、")}</p>}
          {detail.model && <p>模型复核 · {results[detail.model.result]}<br/>{detail.model.explanation}</p>}
          {detail.model?.result === "candidate" && !detail.model.review_steps?.length && <p>这份回执缺少可核对的双侧处置建议。</p>}
          {detail.usage && <details><summary>项目模型用量</summary>
            <p>{detail.usage.model} · {detail.usage.total_tokens == null ? "用量未知" : `${detail.usage.total_tokens} tokens`} · 实扣金额未知</p>
            <small>项目协调连接 {detail.usage.connection_id}</small>
          </details>}
          {detail.closed_bundle && <p>已由评审者关闭 · 固定组合 {detail.closed_bundle}</p>}
          {canDecide && !detail.decision_id && (detail.finding.result==="candidate" || detail.model?.result==="candidate") && <ConfirmImpact detail={detail} issues={issues} revision={revision} api={api} refresh={onDecision}/>}
          <div className="pm-source-pair">{detail.sources.map(source => <Source key={source.id} source={source} issues={issues} step={detail.model?.review_steps?.find(step => step.ref === source.id)}/>)}</div>
        </>}
      </article>)}
    </>}
  </details>;
}
