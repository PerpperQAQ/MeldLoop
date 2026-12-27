function mountEnterpriseReport(host, onDenied) {
  let focusOperation=new URLSearchParams(location.search).get('auditOperation');
  const root=document.createElement('div');
  root.className='obs-pane active enterprise-pane';
  root.innerHTML=`
    <div class="enterprise-context"><span data-field="kind"></span><span data-field="message" role="status"></span></div>
    <div class="enterprise-report" data-field="report" hidden>
      <div class="obs-fbar"><div class="obs-fbar-row">
        <label>项目<select data-obs-select data-field="project" aria-label="企业项目"></select></label>
        <label>员工<select data-obs-select data-field="employee" aria-label="员工"></select></label>
        <label>时间<select data-obs-select data-field="period" aria-label="时间"><option value="all">全部时间</option><option value="week">本周</option><option value="month">本月</option></select></label>
        <label>任务状态<select data-obs-select data-field="status" aria-label="任务状态"></select></label>
        <label>任务关系<select data-obs-select data-field="role" aria-label="任务关系"><option value="">负责或参与</option><option value="owner">负责</option><option value="participant">参与</option></select></label>
        <label>流水模型<select data-obs-select data-field="model" aria-label="流水模型"></select></label>
        <button class="obs-btn" data-field="reset">重置筛选</button>
      </div></div>
      <div class="enterprise-grid" data-field="metrics"></div>
      <section class="obs-card"><h2 class="obs-card-title">项目进展</h2><div class="enterprise-projects" data-field="projects"></div></section>
      <section class="obs-card"><h2 class="obs-card-title">员工用量</h2><div data-field="employees"></div></section>
      <section class="obs-card"><h2 class="obs-card-title">任务明细</h2><div data-field="tasks"></div></section>
      <section class="obs-card"><div class="obs-card-title">用量流水 <button class="obs-btn" data-field="check" aria-expanded="false" aria-controls="enterpriseReconciliation">核对汇总</button></div>
        <p data-field="reconciliation" id="enterpriseReconciliation" role="status" hidden></p>
        <p>执行按运行责任人归属，跨任务的项目协调检查单独计一次。缺少用量的记录列为待回传。</p><div data-field="usage"></div></section>
      <section class="obs-card" data-field="audit" hidden><h2 class="obs-card-title">权限与审计</h2>
        <div class="obs-fbar-row">
          <label>来源项目<select data-field="auditProject" aria-label="审计项目"></select></label>
          <label>变更对象<select data-field="auditMember" aria-label="审计成员"></select></label>
          <label>操作类型<select data-field="auditKind" aria-label="审计操作"><option value="">全部操作</option><option value="grant">授予或变更</option><option value="revoke">撤回</option><option value="expiry">到期</option><option value="participation">任务参与</option><option value="approval">审批与执行</option></select></label>
        </div><p data-field="auditCoverage"></p><div data-field="events"></div></section>
    </div>`;
  host.replaceChildren(root);
  const el = field => root.querySelector('[data-field="'+field+'"]');
  const esc = v => String(v ?? '').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
  const labels = {todo:'待开始',backlog:'待规划',in_progress:'进行中',in_review:'评审中',done:'已完成',completed:'已完成',closed:'已关闭',blocked:'阻塞',cancelled:'已取消'};
  const fmt = n=>Number(n).toLocaleString('zh-CN');
  const number = rows=>rows.reduce((sum,r)=>sum+(r.tokens??0),0);
  const option=(value,title)=>'<option value="'+esc(value)+'">'+esc(title)+'</option>';
  let snapshot, people, projects, tasks;
  const names=(map,id,fallback)=>map.get(id)||fallback;
  const employeeName=id=>names(people,id,id===-1?'项目协调 Agent':id?'员工 #'+id:'待归属');
  const projectName=id=>names(projects,id,id||'待归属项目');
  const projectValue=id=>id?'project/'+id:'unassigned';
  let reconcileOpen=false;
  const updated=v=>v?new Date(v).toLocaleDateString('zh-CN'):'—';
  function table(head,rows){
    if(!rows.length)return '<p class="detail-empty">当前筛选下没有记录。</p>';
    return '<div class="obs-tw"><table class="obs-table"><thead><tr>'+head.map(h=>'<th>'+esc(h)+'</th>').join('')+'</tr></thead><tbody>'+rows.map(cells=>'<tr>'+cells.map(cell=>'<td>'+cell+'</td>').join('')+'</tr>').join('')+'</tbody></table></div>';
  }
  function pick(type,id,name){
    return '<button type="button" class="enterprise-link" data-pick="'+type+'" data-value="'+esc(id)+'">'+esc(name)+'</button>';
  }
  function configure(s) {
    snapshot=s;
    people=new Map(s.employees.map(e=>[e.id,e.name]));
    projects=new Map(s.projects.map(p=>[p.id,p.name]));
    tasks=new Map(s.tasks.map(t=>[t.id,t]));
    for(const t of s.tasks){for(const id of [t.owner,...t.participants])if(id&&!people.has(id))people.set(id,employeeName(id));}
    for(const r of s.usage){if(!people.has(r.employee))people.set(r.employee,employeeName(r.employee));}
    for(const row of [...s.tasks,...s.usage]){
      if(!projects.has(row.project))projects.set(row.project,projectName(row.project));
    }
    const set=(id,html)=>{const prev=el(id).value;el(id).innerHTML=html;if([...el(id).options].some(o=>o.value===prev))el(id).value=prev;};
    set('project',option('','所有项目')+[...projects].map(([id,name])=>option(projectValue(id),name)).join(''));
    set('employee',option('','所有员工')+[...people].map(([id,name])=>option(id,name)).join(''));
    set('model',option('','全部模型')+[...new Set(s.usage.map(r=>r.model?'model/'+r.model:'unknown'))].sort().map(k=>option(k,k==='unknown'?'模型未回传':k.slice(6))).join(''));
    set('status',option('','全部状态')+[...new Set(s.tasks.map(t=>t.status))].map(k=>option(k,labels[k]||k)).join(''));
  }
  function groupBy(items, key){
    const groups=new Map();
    for(const item of items){
      const id=item[key];
      if(!groups.has(id))groups.set(id,[]);
      groups.get(id).push(item);
    }
    return id=>groups.get(id)||[];
  }
  function render(){
    const project=el('project').value, employee=el('employee').value, status=el('status').value;
    el('role').disabled=employee===''||Number(employee)<=0;
    if(el('role').disabled)el('role').value='';
    const role=el('role').value, uid=Number(employee);
    const period=el('period').value, start=new Date();
    start.setHours(0,0,0,0);
    if(period==='week')start.setDate(start.getDate()-(start.getDay()+6)%7);
    if(period==='month')start.setDate(1);
    const inTime=v=>period==='all'||(v && new Date(v)>=start && new Date(v)<=Date.now());
    const projectMatch=id=>!project||project===projectValue(id);
    const windowRuns=snapshot.usage.filter(r=>projectMatch(r.project)&&inTime(r.at)&&(!el('model').value||el('model').value===(r.model?'model/'+r.model:'unknown')));
    const byTask=new Set(windowRuns.map(r=>r.task));
    const matchesRole=t=>employee===''|| (employee==='0'?false:
        ((role!=='participant'&&t.owner===uid)||(role!=='owner'&&t.participants.includes(uid))));
    const unassignedTasks=new Set(windowRuns.filter(r=>!r.employee).map(r=>r.task));
    const selectedTasks=snapshot.tasks.filter(t=>projectMatch(t.project)&&(!status||t.status===status)&&
      (inTime(t.updated)||byTask.has(t.id)) && (matchesRole(t)||(employee==='0'&&unassignedTasks.has(t.id))));
    const ids=new Set(selectedTasks.map(t=>t.id));
    const rows=windowRuns.filter(r=>(employee===''||r.employee===uid)&&(r.task?ids.has(r.task):!status&&!role));
    const runsByEmployee=groupBy(rows,"employee"), runsByTask=groupBy(rows,"task"),runsByProject=groupBy(rows,"project");
    const tasksByProject=groupBy(selectedTasks,"project"),tasksByOwner=groupBy(selectedTasks,"owner");
    const joinedCounts=new Map();
    for(const task of selectedTasks)for(const id of task.participants)joinedCounts.set(id,(joinedCounts.get(id)||0)+1);
    const totalsByEmployee=new Map([...people.keys()].map(id=>[id,number(runsByEmployee(id))]));
    const projectIDs=new Set([...selectedTasks.map(t=>t.project),...rows.map(r=>r.project)]);
    const listedProjects=new Map(projects);
    for(const id of projectIDs)if(!listedProjects.has(id))listedProjects.set(id,projectName(id));
    const shownProjects=[...listedProjects].filter(([id])=>projectMatch(id)&&(project||(!employee&&!status&&period==='all')||projectIDs.has(id)));
    const unknown=rows.filter(r=>r.tokens==null).length;
    const projectSum=shownProjects.reduce((sum,[id])=>sum+number(runsByProject(id)),0);
    const employeeSum=[...people.keys()].reduce((sum,id)=>sum+totalsByEmployee.get(id),0);
    const ledger=number(rows), balanced=projectSum===ledger && employeeSum===ledger;
    el('reconciliation').textContent=(balanced?'已核对':'存在差异')+' · 项目小计 '+fmt(projectSum)+' · 员工及其他归属 '+fmt(employeeSum)+' · 流水合计 '+fmt(ledger)+' Token · '+unknown+' 条待回传';
    el('reconciliation').hidden=!reconcileOpen;
    el('check').setAttribute('aria-expanded',String(reconcileOpen));
    const metrics=[['项目',shownProjects.length],['任务',selectedTasks.length],['已记录 Token',number(rows)],['用量待回传',unknown]];
    el('metrics').innerHTML=metrics.map(([k,n])=>'<div class="obs-kpi"><div class="obs-kpi-label">'+k+'</div><div class="obs-kpi-value"><b class="num">'+fmt(n)+'</b></div></div>').join('');
    el('projects').innerHTML=shownProjects.map(([id,name])=>{
      const ts=tasksByProject(id),rs=runsByProject(id);
      return '<button class="enterprise-project '+(projectValue(id)===project?'selected':'')+'" data-pick="project" data-value="'+esc(projectValue(id))+'"><b>'+esc(name)+'</b><small>'+ts.length+' 项任务 · '+ts.filter(t=>t.status==='blocked').length+' 项阻塞 · '+fmt(number(rs))+' Token</small></button>';
    }).join('')||'<p class="detail-empty">当前筛选下没有项目。</p>';
    function employeeRow([id,name]){
      const owned=id>0?tasksByOwner(id).length:0, joined=joinedCounts.get(id)||0;
      const rs=runsByEmployee(id);
      if(employee!==''?id!==uid:(!owned&&!joined&&!rs.length&&(project||status||period!=='all'||!id)))return [];
      return [[pick('employee',id,name),owned,joined,rs.length,fmt(number(rs)),rs.filter(r=>r.tokens==null).length]];
    }
    el('employees').innerHTML=table(['归属','负责','参与','流水笔数','已记录 Token','待回传'],[...people].sort(([a],[b])=>totalsByEmployee.get(b)-totalsByEmployee.get(a)).flatMap(employeeRow));
    el('tasks').innerHTML=table(['任务 / 项目','进展','负责人','参与人','最近更新','筛选内 Token'],selectedTasks.map(t=>{
      const rs=runsByTask(t.id);
      return ['<details><summary>'+esc(t.title)+'</summary><small>'+esc(projectName(t.project))+' · '+esc(t.id)+'</small><small>用量流水：'+(rs.map(r=>esc(r.id)).join('、')||'无')+'</small></details>','<span class="obs-pill">'+esc(labels[t.status]||t.status)+'</span>',t.owner?pick('employee',t.owner,employeeName(t.owner)):'待指派',t.participants.map(id=>pick('employee',id,employeeName(id))).join('、')||'—',updated(t.updated),fmt(number(rs))];
    }));
    renderAudit();
    el('usage').innerHTML=table(['流水编号','任务 / 项目','用量归属','记录日期','输入','输出','合计 Token','模型 / 连接'],rows.map(r=>[('<details><summary>'+esc(r.id)+'</summary><small>缓存读取 '+(r.cacheRead==null?'未回传':fmt(r.cacheRead))+' · 缓存写入 '+(r.cacheWrite==null?'未回传':fmt(r.cacheWrite))+'</small><small>'+(r.costUsd==null?'费用待核对':(r.costStatus==='reported'?'回执金额 ':'估算金额 ')+esc(r.costUsd)+' USD')+'</small></details>')+(r.requestId?'<small>'+esc(r.requestId)+'</small>':'')+(r.outcome?'<small>'+esc(({not_sent:'未发起调用',failed:'调用失败',unknown:'结果待核对',responded:'已收到响应'})[r.outcome]||r.outcome)+'</small>':''),esc(tasks.get(r.task)?.title||(r.related?r.related.map(id=>tasks.get(id)?.title||id).join('、'):'未关联任务'))+'<small>'+esc(projectName(r.project))+'</small>',esc(employeeName(r.employee)),updated(r.at),r.input==null?'—':fmt(r.input),r.output==null?'—':fmt(r.output),r.tokens==null?'待回传':fmt(r.tokens),esc([r.executor,r.model||"模型未回传",r.connection].filter(Boolean).join(" / "))+(r.receiptSeq?"<small>运行回执 #"+esc(r.receiptSeq)+"</small>":"")]));
  }
  let auditRows=[],auditVersion=0;
  const sourceName=s=>({member:'成员服务',platform:'平台',desktop:'本机维护工具'})[s]||s;
  const ident=(s,id)=>s+'/'+id;
  function renderAudit(){
    if(!snapshot || el('audit').hidden)return;
    const scope=el('auditProject').value,member=el('auditMember').value,kind=el('auditKind').value;
    const platformProject=el('project').value,employee=el('employee').value;
    const period=el('period').value,from=new Date();
    from.setHours(0,0,0,0);
    if(period==='week')from.setDate(from.getDate()-(from.getDay()+6)%7);
    if(period==='month')from.setDate(1);
    const selected=auditRows.filter(e=>(!scope||ident(e.source,e.project)===scope)&&(!member||ident(e.source,e.member)===member)
      &&(!platformProject||(e.companyProject&&projectValue(e.companyProject)===platformProject))
      &&(!employee||(e.companyMember===employee))&&(period==='all'||(new Date(e.at)>=from&&new Date(e.at)<=Date.now()))
      &&(!kind||kind===eventKind(e)));
    function eventKind(e){if(e.after==='expired')return 'expiry';if(['history.decision','github.approval'].includes(e.capability))return 'approval';if(e.capability==='task.participation')return 'participation';return !e.after||e.after==='revoked'?'revoke':'grant';}
    const states={member:'成员',maintainer:'维护者',viewer:'观察者',owner:'负责人',active:'有效',revoked:'已撤回',expired:'已过期',participant:'参与中',pending:'待审批',executing:'已批准，执行中',completed:'执行成功',unknown:'执行结果待核实',approved:'已批准',rejected:'已拒绝'};
    const permissions={'project.role':'项目角色','task.read':'查看任务成果','task.participation':'任务参与关系','enterprise.report':'企业报表','enterprise.audit':'企业审计','history.decision':'完整历史审批','github.approval':'托管操作审批'};
    const principal=(id,mapped)=>id ? (mapped?employeeName(Number(mapped)):'账号待核实')+' · '+id:'操作者未记录';
    el('events').innerHTML=table(['变更时间','来源及项目','操作者','对象','权限变化','凭据'],selected.map(e=>[
      esc(new Date(e.at).toLocaleString('zh-CN')),esc(sourceName(e.source)+' · '+(e.companyProject?projectName(e.companyProject):e.project||'企业级')),
      esc(e.outcome==='term_expired'?'授权期限届满':e.source==='desktop'?'macOS 用户 #'+e.actor:principal(e.actor,e.companyActor)),esc(principal(e.member,e.companyMember)),esc((e.outcome&&['pending','unconfirmed'].includes(e.outcome)?'结果待核实 · 意图 ':'')+(permissions[e.capability]||e.capability)+' · '+(states[e.before]||e.before||'无')+' → '+(states[e.after]||e.after||'无')),
      '<details data-operation="'+esc(e.operation)+'"><summary>核对记录</summary><small>事件 '+esc(e.id)+'</small><small>操作 '+esc(e.operation)+'</small>'+(e.revision?'<small>权限版本 '+esc(e.revision)+'</small>':'')+'<small>涉及任务 '+esc(e.tasks.join('、')||'无具体任务记录')+'</small></details>'
    ]));
  }
  function clearAudit(){
    auditVersion++;auditRows=[];el('audit').hidden=true;
    for(const id of ['events','auditProject','auditMember','auditCoverage'])el(id).replaceChildren();
  }
  async function loadAudit(serial){
    const version=++auditVersion;
    try{
      const res=await fetch('/api/enterprise/audit',{cache:'no-store'});
      if(!res.ok)throw Error(String(res.status));
      const data=await res.json();if(version!==auditVersion||serial!==request||!root.isConnected)return;
      if(!el('audit').hidden && JSON.stringify(data)===JSON.stringify(auditRows))return;
      auditRows=data;
      el('auditCoverage').textContent=data.length?'最早可核对记录 · '+new Date(data[data.length-1].at).toLocaleString('zh-CN'): '当前没有已采集的权限记录。';
      for(const [field,key] of [['auditProject','project'],['auditMember','member']]){
        const prev=el(field).value;
        const choices=new Map(data.map(e=>[ident(e.source,e[key]),sourceName(e.source)+' · '+(key==='project'?(e.companyProject?projectName(e.companyProject):e.project):(e.companyMember?employeeName(Number(e.companyMember)):'账号待核实')+' · '+e.member)]));
        el(field).innerHTML=option('','全部')+[...choices].map(([id,name])=>option(id,name)).join('');
        if(choices.has(prev))el(field).value=prev;
      }
      el('audit').hidden=false;renderAudit();
      if(focusOperation){
        const detail=Array.from(el('events').querySelectorAll('details')).find(item=>item.dataset.operation===focusOperation);
        if(detail){detail.open=true;detail.scrollIntoView({block:'center'});focusOperation=null;}
      }
    }catch{if(version===auditVersion&&serial===request&&root.isConnected)clearAudit();}
  }
  let request=0;
  let selects=[];
  async function load(){
    const serial=++request;
    el('report').hidden=true;el('message').textContent='正在读取企业数据…';
    try{
      const response=await fetch('/api/enterprise/overview',{cache:'no-store'});
      if(!root.isConnected||serial!==request)return;
      if([401,403].includes(response.status))onDenied();
      if(!response.ok)throw Error(response.status===403?'当前账号没有企业报表权限。':response.status===401?'请先登录工作台。':'企业数据读取失败，请刷新重试。');
      const data=await response.json();if(serial!==request||!root.isConnected)return;
      el('kind').textContent=response.headers.get('X-MeldLoop-Sample')==='enterprise'?'预置演示数据':'企业报表';
      configure(data);render();el('report').hidden=false;
      await loadAudit(serial);if(serial!==request||!root.isConnected)return;
      if(!selects.length)selects=obsEnhanceSelects(root);
      el('message').textContent='覆盖当前企业全部项目，时间按任务更新或运行日期筛选。';
    }catch(e){
      if(serial!==request||!root.isConnected)return;
      clearAudit();snapshot=null;people=null;projects=null;tasks=null;
      for(const id of ['project','employee','model','status','metrics','projects','employees','tasks','usage','reconciliation'])el(id).replaceChildren();
      el('message').textContent=e.message;
    }
  }
  el('check').onclick=()=>{reconcileOpen=!reconcileOpen;render();};

  for(const id of ['project','employee','role','status','period','model'])el(id).onchange=render;
  el('reset').onclick=()=>{for(const id of ['project','employee','role','status','model','auditProject','auditMember','auditKind'])el(id).value='';el('period').value='all';render();};
  el('report').onclick=e=>{const b=e.target.closest('[data-pick]');if(b){el(b.dataset.pick).value=b.dataset.value;render();}};
  for(const id of ['auditProject','auditMember','auditKind'])el(id).onchange=renderAudit;
  let checking=false;
  async function recheck(){
    if(checking||!root.isConnected||document.hidden)return;
    checking=true;
    try{
      const serial=request;
      const res=await fetch('/api/enterprise/access',{cache:'no-store'});
      const ok=res.ok&&(await res.json()).allowed;
      if(serial!==request||!root.isConnected)return;
      if(!ok){clearAudit();await load();}else if(!snapshot||el('report').hidden){await load();}else await loadAudit(serial);
    }catch{clearAudit();await load();}
    finally{checking=false;}
  }
  const timer=setInterval(recheck,2500);
  window.addEventListener('focus',recheck);
  load();
  return {root,load,dispose(){
    request++;clearInterval(timer);window.removeEventListener('focus',recheck);
    for(const picker of selects)picker.dispose();
    root.remove();
  }};
}
