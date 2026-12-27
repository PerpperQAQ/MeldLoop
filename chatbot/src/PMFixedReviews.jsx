import {useEffect, useState} from "react";
import DOMPurify from "dompurify";

const states = {
  passed:"检查通过", failed:"检查失败", incomplete:"缺少必需检查或任务修改", unknown:"检查结果未知",
  stale:"依据已过期", superseded:"已有新版", unavailable:"证据不可读取", confirmed:"已确认",accepted:"已采纳", closed:"已关闭",
  changes_requested:"已要求修改", pending:"待执行", running:"执行中", succeeded:"成功"
};
const groups = {review:"成果评审",close:"分歧关闭",integration:"集成",release:"发布",knowledge:"有效知识"};

function Preview({value}) {
  const html = DOMPurify.sanitize(value.page, {ALLOWED_TAGS:["main","section","article","header","footer","h1","h2","h3","p","span","strong","table","tbody","thead","tr","td","th","ul","ol","li","div","small","br"], ALLOWED_ATTR:[]});
  return <>
    <iframe title="预约成果预览" sandbox="" srcDoc={'<meta http-equiv="Content-Security-Policy" content="default-src '+ "'none'" +'">'+html}/>
    <details><summary>API 响应</summary><pre>{JSON.stringify(value.response,null,2)}</pre></details>
  </>;
}
function HostedDelivery({record}) {
  const url = "https://github.com/" + record.repository;
  return <details className="pm-hosted-delivery"><summary>GitHub 测试发布 · {record.tag}</summary>
    <p>{record.repository} · {record.environment}（临时测试环境）</p>
    <p><a href={url+"/pull/"+record.pr}>查看 PR #{record.pr}</a>{" · "}
      <a href={url+"/actions/runs/"+record.ci}>查看合并检查</a>{" · "}
      <a href={url+"/actions/runs/"+record.staging}>查看部署验证</a>{" · "}
      <a href={url+"/releases/tag/"+encodeURIComponent(record.tag)}>查看预发布包</a></p>
    <dl><dt>合并提交</dt><dd><code>{record.commit}</code></dd>
      <dt>发布包 SHA-256</dt><dd><code>{record.artifact_sha256}</code></dd>
      <dt>部署记录</dt><dd>#{record.deployment} · {new Date(record.recorded_at).toLocaleString()}</dd>
    </dl>
  </details>;
}

function ReviewActions({actions}) {
  const simulated = a => a.target === "local-simulation" && (a.kind === "integration" || a.kind === "release");
  const line = a => <p key={a.id}>{groups[a.kind]} · {states[a.state]}</p>;
  const samples = actions.filter(simulated);
  return <>
    {actions.filter(a => !simulated(a)).map(line)}
    {samples.length > 0 && <details><summary>本地模拟的集成与发布记录</summary>{samples.map(line)}</details>}
  </>;
}

export default function PMFixedReviews({decision, api, revision, canReview, refresh, initialBundle}) {
  const [open,setOpen]=useState(!!initialBundle);
  const [rows,setRows]=useState([]), [active,setActive]=useState(initialBundle || ""), [detail,setDetail]=useState(null);
  const [error,setError]=useState(""), [busy,setBusy]=useState(false);
  const path='/decisions/'+decision.id+'/bundles';
  useEffect(()=>{
    if(!open)return;
    let live=true;
    let pending=false;
    async function read(){
      if(pending)return;
      pending=true;
      let result=[];
      try {
        result=await api(path);
        const value=active==='development'?await api('/decisions/'+decision.id+'/development-preview'):active?await api(path+'/'+active):null;
        if(live){setRows(result);setDetail(value);setError("");}
      } catch(e){if(live){
        setRows(result);setDetail(null);
        setError(active==='development' && result.length && [404,503].includes(e.status)
          ? "当前开发预览不可用，可选择已登记的固定版本。" : e.message);
      }}
      finally{pending=false;}
    }
    read();const timer=setInterval(read,2500);
    return ()=>{live=false;clearInterval(timer);};
  },[path,decision.id,api,active,revision,open]);
  async function write(url,body){
    setBusy(true);
    try{await api(url,{expected_revision:revision,...body});setError("");await refresh();}
    catch(e){setError(e.message);}finally{setBusy(false);}
  }
  const action=(kind,state)=>write('/bundles/'+active+'/actions',{kind,decision:state});
  return <details open={open} className="pm-fixed-review" onToggle={e=>{if(e.target===e.currentTarget)setOpen(e.currentTarget.open);}}><summary>固定版本评审</summary>
    {canReview && <form onSubmit={e=>{e.preventDefault();write(path,{candidate_ref:new FormData(e.currentTarget).get("ref")});}}>
      <label>构建回执编号<input name="ref" required pattern="[0-9a-f]{64}"/></label><button disabled={busy}>登记固定版本</button>
    </form>}
    <button onClick={()=>{setDetail(null);setActive("development");}}>查看当前开发预览</button>
    {error && <p role="alert">{error}</p>}
    {!rows.length && !error && <p>尚无已登记版本。</p>}
    {rows.map(v=><p key={v.bundle.id}><button onClick={()=>{setDetail(null);setActive(v.bundle.id);}}>查看版本 {v.bundle.revision}</button> · {states[v.status]}</p>)}
    {detail && active==="development" && <Preview value={detail}/>}
    {detail && active!=="development" && <article><h4>版本 {detail.bundle.revision} · {states[detail.status]}</h4>
      {detail.manifest && <><Preview value={detail}/><details><summary>组件和检查依据</summary>
        <p>主线提交 {detail.manifest.components.main_commit}</p>
        {Object.entries(detail.manifest.components.files).map(([name,sha])=><p key={name}>{name} · {sha}</p>)}
        {detail.manifest.checks.map(c=><details key={c.name}><summary>{c.name} · {states[c.state]}</summary><p>{c.log}</p><pre>{detail.logs?.[c.name]}</pre></details>)}</details></>}
      {detail.hosted_delivery && <HostedDelivery record={detail.hosted_delivery}/>}
      <ReviewActions actions={detail.actions}/>
      {canReview && detail.status==="passed" && detail.actions.filter(a=>a.kind==="review").at(-1)?.state==="accepted" && !detail.actions.some(a=>a.kind==="knowledge") && <details>
        <summary>将这项决定保存为项目知识</summary><p>{decision.instruction}</p>
        <form onSubmit={e=>{e.preventDefault();const f=new FormData(e.currentTarget);write('/bundles/'+active+'/actions',{kind:"knowledge",decision:"confirmed",text:f.get("reason"),acceptance:f.get("limits")});}}>
          <label>采用原因<textarea name="reason" required maxLength={1000}/></label>
          <label>适用范围与限制<textarea name="limits" required maxLength={1000}/></label>
          <button disabled={busy}>确认发布知识</button></form></details>}
      {canReview && detail.status==="passed" && !detail.actions.some(a=>a.kind==="close") && <>
        <button disabled={busy} onClick={()=>action("review","accepted")}>采纳此版本</button>
        <button disabled={busy} onClick={()=>action("review","changes_requested")}>要求修改</button>
        {detail.actions.filter(a=>a.kind==="review").at(-1)?.state==="accepted" && <button disabled={busy} onClick={()=>action("close","closed")}>关闭本项分歧</button>}
      </>}
    </article>}
  </details>;
}
