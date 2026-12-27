// The native project switcher and browser navigation own this view's scope.
let coordinationLoad = 0;
let coordinationPoll;
const coordinationStates = {
  armed:'等待任务变更', running:'正在分析', candidate:'发现分歧 · 待确认',
  closed:'已关闭', assigned:'已分派', no_conflict_in_coverage:'两项要求一致', insufficient_information:'需要补充依据',
  retried:'已重新提交', cancelled:'已取消', stale:'需重新选择来源', failed:'分析失败', unknown:'调用结果待核对'
};
function coordinationProposal(check,members) {
  const esc=escapeHTML;
  const result=check.result || {};
  const owners=members.map(m=>`<option value="${esc(m.id)}">${esc(m.name)}</option>`).join('');
  return `<details class="coord-proposal"><summary>核对分派方案</summary><form data-confirm="${esc(check.id)}">
    <label>处理决定<textarea name="instruction" required maxlength="2000">${esc(result.instruction || '')}</textarea></label>
    ${(check.sources||[]).map((s,i)=>{const task=result.tasks?.[i]||{}; return `<fieldset><legend>${esc(s.title)}</legend>
      <label>任务名称<input name="title${i}" required maxlength="200" value="${esc(task.title || s.title)}"></label>
      <label>负责人<select name="owner${i}" required>${members.length===1?'':'<option value="">选择项目成员</option>'}${owners}</select></label>
      <label>验收条件<textarea name="acceptance${i}" required maxlength="2000">${esc(task.acceptance || '')}</textarea></label></fieldset>`}).join('')}
    <button type="submit" class="button primary">确认并分派两项任务</button></form></details>`;
}
function coordinationClosure(check, members, historical) {
  const closure = check.decision?.closure;
  if (!closure) return '';
  const esc = escapeHTML;
  const author = members?.find(m => m.id === closure.by)?.name || '#' + closure.by;
  const tasks = check.decision.tasks.map(task => `<p>${esc(task.title)} · <code>${esc(closure.commits[task.issueId])}</code></p>`).join('');
  return `<details class="coord-closure"><summary>关闭依据</summary>
    <p>确认人 · ${esc(author)} · ${esc(new Date(closure.at).toLocaleString())}</p>${tasks}
    <p>组合版本 · <code>${esc(closure.main)}</code></p>
    <p>评审回执 · <code>${esc(closure.bundle)}</code></p>
    ${historical ? `<details data-review="${esc(check.id)}"><summary>核对恢复的测试结果</summary><div aria-live="polite"></div></details>` : ''}</details>`;
}
function coordinationReviewControls(check, desk, project, registryAvailable) {
  const tasks = check.decision?.tasks || [];
  const completed = tasks.filter(task => desk.issues?.some(issue => issue.id === task.issueId && issue.completed)).length;
  const submitted = tasks.filter(task => desk.issues?.some(issue => issue.id===task.issueId && issue.status==='in_review')).length;
  const missing = [];
  if (completed !== 2) missing.push(`两项分派已完成 ${completed}/2。${submitted ? `其中 ${submitted} 项已交付待评审。` : ''}负责人可先查看交付和测试，确认两项需求完成后再关闭分歧。`);
  if (!desk.hasRepository) {
    const setup = desk.role === 'owner'
      ? `<a href="${escapeHTML(projectAdminHash(project, 'repos'))}">关联代码仓库</a>` : '请项目 Owner 关联代码仓库';
    missing.push(`项目尚未关联代码仓库。${setup}`);
  }
  if (!registryAvailable) missing.push('工作台尚未接入构建服务的评审回执目录。');
  if (missing.length) return `<section aria-label="固定版本评审"><strong>固定版本评审</strong>${missing.map(item => `<p>${item}</p>`).join('')}<button type="button" class="button ghost" data-refresh-review>刷新评审条件</button></section>`;
  return `<details class="coord-proposal"><summary>核对并关闭分歧</summary><form data-close="${escapeHTML(check.id)}"><label>固定版本评审回执<input name="bundle" required pattern="[0-9a-f]{64}" maxlength="64"></label><button type="submit" class="button">确认该版本并关闭</button></form></details>`;
}
function coordinationRecord(check,desk,reviewer,project,connected,reviewAvailable=false,historical=false) {
  const esc=escapeHTML;
  const issues=desk.issues||[];
  const titles=[check.leftIssue,check.rightIssue].map(id=>issues.find(i=>i.id===id)?.title || id);
  const receipt=check.receipt || {};
  const credentialErrors={credential_unavailable:'本次检查未能读取发起人的协调凭据。',route_changed:'模型连接已更改，请核对当前模型后重试。',http_404:'模型服务未找到请求的模型，请核对模型 ID。',http_401:'模型服务拒绝了本次检查的密钥。',http_403:'当前密钥没有本次模型调用权限。'};
  const credentialError=credentialErrors[receipt.error];
  const link=id=>`/?projectId=${encodeURIComponent(project)}&issueId=${encodeURIComponent(id)}#/issues`;
  const sources=(check.sources||[]).map(s=>`<div><a href="${link(s.issue)}">${esc(s.title)}</a><p>${esc(s.text)}</p></div>`).join('');
  const assigned = (check.decision?.tasks || []).map(task => {
    const owner = desk.members?.find(member => member.id === task.owner)?.name || '#' + task.owner;
    const issue = issues.find(item => item.id === task.issueId);
    const status = issue?.status ? ' · ' + esc(issueStatusLabel(issue.status)) : '';
    return `<p><a href="${link(task.issueId)}">${esc(task.title)}</a> · ${esc(owner)}${status}</p>`;
  }).join('');
  return `<article><header><h2>${esc(coordinationStates[check.state]||check.state)}</h2><small>${esc(new Date(check.updatedAt).toLocaleString())}</small></header>
    <p>${esc(check.result?.explanation || titles.join(' / '))}</p>
    ${check.modelProvider?`<small>本次模型 · ${esc(coordinationRouteLabel({provider:check.modelProvider,model:check.requestedModel}))}</small>`:''}
    ${sources?`<details><summary>两项任务的依据</summary>${sources}</details>`:''}
    ${receipt.id?`<small>${esc(receipt.model)} · ${esc(receipt.usage?.total_tokens ?? '用量待核对')} tokens · 回执 ${esc(receipt.id)}</small>`:''}
    ${check.seriesId||check.reviewFocus?`<p>观察范围 · ${({rule_conflict:"规则矛盾",interface_incompatible:"接口不兼容"})[check.reviewFocus]||"规则与接口"}${check.state==="armed"?" · 剩余 "+(check.remaining||1)+" 次":""}</p>`:''}
    ${credentialError?`<p>${esc(credentialError)}</p>`:receipt.error?`<p>调用记录 ${esc(receipt.error)}</p>`:''}
    ${credentialError&&check.state==='failed'&&reviewer&&connected?`<button type="button" class="button" data-retry="${esc(check.id)}">使用当前模型重试</button>`:''}
    ${check.decision?.instruction?`<p>处理决定 · ${esc(check.decision.instruction)}</p>`:''}
    ${check.state==='candidate'&&reviewer?coordinationProposal(check,desk.members||[]):''}${assigned}
    ${coordinationClosure(check,desk.members,historical)}
    ${check.state==='assigned'&&reviewAvailable&&!historical?`<details data-pending-review="${esc(check.id)}"><summary>查看两项交付和同版测试</summary><div aria-live="polite"></div></details>`:''}
    ${check.state==='assigned'&&reviewer&&!historical?coordinationReviewControls(check,desk,project,reviewAvailable):''}
    ${(check.state==='armed'||(check.state==='running'&&check.remaining>1))&&reviewer?`<button class="button ghost" data-cancel="${esc(check.id)}">${check.seriesId?'停止后续检查':'取消本次检查'}</button>`:''}</article>`;
}
async function loadProjectCoordinator() {
  const stamp=++coordinationLoad;
  clearTimeout(coordinationPoll);
  const project=state.projectFilter;
  const live=()=>stamp===coordinationLoad && state.currentView==='coordinator' && project===state.projectFilter;
  const root=$('#coordDesk');
  $('#coordRefresh').onclick=loadProjectCoordinator;
  $('#coordProject').textContent=(state.data.projects||[]).find(p=>p.id===project)?.name || '';
  root.textContent=project?'正在读取协调记录…':'请先在工作台选择项目。';
  if(!project)return;
  const base=`/api/projects/${encodeURIComponent(project)}/coordination`;
  try {
    const {desk,connected,route,historyAvailable,reviewAvailable}=await api(base,{silent:true});
    if(!live())return;
    const reviewer=['owner','maintainer'].includes(desk.role);
    const checks=desk.checks || [];
    const issues=desk.issues || [];
    const active=checks.some(c=>['armed','running'].includes(c.state));
    let controls='';
    if(reviewer&&connected&&!active&&issues.length>=2){
      const options=issues.map(i=>`<option value="${escapeHTML(i.id)}">${escapeHTML(i.title)}</option>`).join('');
      controls=`<details class="coord-watch"><summary>设置任务变更检查</summary><form data-arm><p>任一任务的标题或说明改变后，将这两项的标题和说明发送给 ${escapeHTML(coordinationRouteLabel(route))} 检查。每个新版本组合最多调用一次，失败或缺资料后停止。</p>
        <label>来源任务<select name="left">${options}</select></label><label>关联任务<select name="right">${options}</select></label><label>评审范围<select name="reviewFocus"><option value="">规则与接口</option><option value="rule_conflict">规则矛盾</option><option value="interface_incompatible">接口不兼容</option></select></label><label>最多检查次数<input type="number" name="budget" min="1" max="8" value="1" required></label><button type="submit" class="button">启用检查</button></form></details>`;
    } else if(issues.length<2)controls='<p>从需求列表添加两项带有说明的任务，即可设置变更检查。</p>';
    const credential=reviewer?`<div class="coord-credential"><span>我的协调模型 · ${connected?escapeHTML(coordinationRouteLabel(route)):'尚未选择模型'}</span><button type="button" class="button ghost" data-coord-key>${connected?'管理模型连接':'去配置模型'}</button></div>`:'';
    root.innerHTML=credential+checks.map(c=>coordinationRecord(c,desk,reviewer,project,connected,reviewAvailable)).join('')+(!checks.length?'<article>当前项目还没有协调记录。</article>':'')+controls;
    if(historyAvailable){
      const history=document.createElement('details');
      history.innerHTML='<summary>查看恢复副本</summary><div aria-live="polite"></div>';
      root.append(history);
      let revision=0;
      history.ontoggle=async()=>{
        const current=++revision;
        const content=history.querySelector('div');
        content.textContent='';
        if(!history.open)return;
        content.textContent='正在核对当前项目权限…';
        try{
          const view=await api(`${base}/history`,{silent:true});
          if(!live()||current!==revision||!history.open)return;
          content.innerHTML=(view.checks||[]).map(c=>coordinationRecord(c,{members:view.members},false,project,false,false,true)).join('') || '副本中没有当前可查看的协调记录。';
          for (const panel of content.querySelectorAll('[data-review]')) {
            let request = 0;
            panel.ontoggle = async () => {
              const serial = ++request;
              const output = panel.querySelector('div');
              output.textContent = '';
              if (!panel.open) return;
              output.textContent = '正在验证恢复的评审文件…';
              const visible = () => live() && current===revision && panel.isConnected && panel.open && request===serial;
              try {
                const result = await api(`${base}/history/${encodeURIComponent(panel.dataset.review)}/review`, {silent:true});
                if (!visible()) return;
                const tasks = view.checks.find(c => c.id===panel.dataset.review).decision.tasks;
                const rows = result.checks.map(c => {
                  const name = c.name==='fullstack' ? '组合测试' : tasks.find(t => c.name==='task/'+t.issueId)?.title || c.name;
                  const line = document.createElement('p');
                  line.textContent = `${name} · ${c.state==='passed'?'通过':c.state}`;
                  return line;
                });
                output.replaceChildren(...rows);
              } catch (e) { if (visible()) output.textContent = e.message; }
            };
          }
        }catch(e){if(live()&&current===revision)content.textContent=e.message;}
      };
    }
    for (const panel of root.querySelectorAll('[data-pending-review]')) {
      panel.ontoggle=async()=>{
        if(!panel.open)return;
        const box=panel.querySelector('div'), id=panel.dataset.pendingReview;
        try {
          const result=await api(`${base}/${encodeURIComponent(id)}/review`,{silent:true});
          if(!live()||!panel.isConnected)return;
          const issues=desk.issues||[], esc=escapeHTML;
          const rows=result.checks.map(check=>{
            const task=check.name.startsWith('task/')?check.name.slice(5):'';
            const issue=issues.find(item=>item.id===task);
            return `<li>${esc(task?(issue?`#${issue.number} ${issue.title}`:task):'同版组合测试')} · 已通过<br><code>${esc(task?result.commits[task]:result.main)}</code><details><summary>测试记录</summary><code>${esc(check.log)}</code><ul>${(result.cases?.[check.name]||[]).map(name=>`<li>${esc(name)}</li>`).join('')}</ul></details></li>`;
          });
          box.innerHTML=`<p>仓库 · ${esc((state.data.repositories||[]).find(r=>r.id===result.repository)?.name||result.repository)}</p><p>来源版本 · ${result.rules.map(ref=>esc(ref)).join(' · ')}</p><ul>${rows.join('')}</ul><p>评审回执 · <code>${esc(result.bundle)}</code></p>`;
          const field=panel.closest('article')?.querySelector('[name=bundle]');if(field)field.value=result.bundle;
        }catch(e){box.textContent=e.message}
      };
    }
    root.querySelectorAll('[data-refresh-review]').forEach(button => button.onclick = () => loadProjectCoordinator());
    const setup=root.querySelector('[data-coord-key]');
    if(setup)setup.onclick=()=>gotoCredential('coordinationApiKey');
    if(root.querySelector('[name=right]'))root.querySelector('[name=right]').selectedIndex=1;
    async function write(button,path,method,body) {
      if(!live()||button.disabled)return;
      button.disabled=true;
      try {await api(path,{method,body:body===undefined?undefined:JSON.stringify(body)});if(live())await loadProjectCoordinator();}
      catch(e){if(live())toast(e.message,'err');}finally{button.disabled=false;}
    }
    root.querySelectorAll('form').forEach(form=>form.onsubmit=e=>{
      e.preventDefault();const data=new FormData(form);
      const btn=form.querySelector('button[type=submit]');
      if(form.hasAttribute('data-close')){
        write(btn,`${base}/${encodeURIComponent(form.dataset.close)}/close`,'POST',{bundle:data.get('bundle')});return;
      }
      if(form.hasAttribute('data-arm')){
        if(data.get('left')===data.get('right')){toast('请选择两项不同任务','err');return;}
        write(btn,base,'POST',{route,budget:Number(data.get('budget')),reviewFocus:data.get('reviewFocus'),left:data.get('left'),right:data.get('right')});return;
      }
      const tasks=[0,1].map(i=>({title:data.get('title'+i),owner:Number(data.get('owner'+i)),acceptance:data.get('acceptance'+i)}));
      write(btn,`${base}/${encodeURIComponent(form.dataset.confirm)}/confirm`,'POST',{instruction:data.get('instruction'),tasks});
    });
    root.querySelectorAll('[data-retry]').forEach(btn=>btn.onclick=()=>write(btn,`${base}/${encodeURIComponent(btn.dataset.retry)}/retry`,'POST',{route}));
    root.querySelectorAll('[data-cancel]').forEach(btn=>btn.onclick=()=>write(btn,`${base}/${encodeURIComponent(btn.dataset.cancel)}`,'DELETE'));
    if(active)coordinationPoll=setTimeout(()=>{if(live()&&!root.querySelector('details[open] form'))loadProjectCoordinator();},4000);
  } catch(e){
    if(!live())return;
    const sample=$('#coordMemberSample');
    root.textContent=e.status===403 && sample && !sample.hidden
      ? '当前身份无法查看这个项目的协调记录。选择“以预约样例成员查看依据”可打开演示项目。'
      : e.message;
  }
}
