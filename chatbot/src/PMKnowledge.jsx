import {useState} from "react";
import {useProjectSnapshot} from "./useProjectSnapshot";

const states = {effective:"现行有效",superseded:"已有新版",stale:"依据已过期",unavailable:"证据不可读",withdrawn:"采纳已撤回",failed:"检查失败",unknown:"检查结果未知",incomplete:"检查不完整"};

export default function PMKnowledge({project,api,refreshKey,openBundle}) {
  const {data,error} = useProjectSnapshot(api,"/projects/"+project+"/knowledge",refreshKey);
  const [query,setQuery] = useState("");
  const [scope,setScope] = useState("");
  const [history,setHistory] = useState(false);
  if (error) return <p role="alert">{error}</p>;
  if (!data) return <p role="status">正在读取规则与知识…</p>;
  const titles = new Map(data.tasks.map(x=>[x.id,x.title]));
  const matches = values => values.join(" ").toLocaleLowerCase().includes(query.trim().toLocaleLowerCase());
  const rules = data.rules.filter(r=>(history || r.state==="effective") && (!scope || r.scope_id===scope || r.scope_id===project) && matches([r.name,r.body,r.id,titles.get(r.scope_id)]));
  const entries = data.entries.filter(k=>(history || k.state==="effective") && (!scope || k.tasks.includes(scope)) && matches([k.instruction,k.reason,k.limits,...k.tasks.map(id=>titles.get(id)),...k.rules.map(id=>data.rules.find(r=>r.id===id)?.name),...k.rules]));
  function showRule(id) {
    setHistory(true);setScope("");setQuery("");
    window.requestAnimationFrame(()=>{
      const element=window.document.getElementById("rule-"+id);
      if(element){element.open=true;element.focus();element.scrollIntoView({block:"center"});}
    });
  }
  return <div className="ov-content">
    <div className="pm-filters">
      <label>搜索规则或解法<input type="search" value={query} onChange={e=>setQuery(e.target.value)} placeholder="关键词或来源编号"/></label>
      <label>适用任务<select value={scope} onChange={e=>setScope(e.target.value)}><option value="">全部任务</option>{data.tasks.map(t=><option key={t.id} value={t.id}>{t.title}</option>)}</select></label>
      <label className="pm-check"><input type="checkbox" checked={history} onChange={e=>setHistory(e.target.checked)}/>包含历史版本</label>
    </div>
    <section className="pm-panel"><h2>已确认的解法</h2>
      {!entries.length && <p>当前范围没有符合条件的已确认解法。</p>}
      {entries.map(k=><article key={k.id}><h3>{k.instruction}</h3><p>{states[k.state] || k.state} · {k.tasks.map(id=>titles.get(id)).join("、")}</p>
        <details><summary>采用原因与依据</summary><p>采用原因 · {k.reason}</p><p>适用限制 · {k.limits}</p>
          {k.rules.map(id=><button key={id} onClick={()=>showRule(id)}>查看规则 · {data.rules.find(r=>r.id===id)?.name} v{data.rules.find(r=>r.id===id)?.version}</button>)}
          <button onClick={()=>openBundle(k.decision,k.bundle)}>查看确认时的固定成果</button>
          {k.newer_bundle && <button onClick={()=>openBundle(k.decision,k.newer_bundle)}>查看新版成果</button>}
        </details></article>)}
    </section>
    <section className="pm-panel"><h2>已确认的规则</h2>
      {!rules.length && <p>当前范围没有符合条件的规则。</p>}
      {rules.map(r=><details key={r.id} id={"rule-"+r.id} tabIndex={-1}><summary>{r.name} · v{r.version} · {states[r.state]}</summary>
        <p>{titles.get(r.scope_id) || "全项目"}</p><pre>{r.body}</pre><small>来源编号 {r.id}</small>
        {r.replaced_by && <button onClick={()=>showRule(r.replaced_by)}>查看替代版本</button>}
        {r.previous_id && <button onClick={()=>showRule(r.previous_id)}>查看上一版</button>}
      </details>)}
    </section>
  </div>;
}
