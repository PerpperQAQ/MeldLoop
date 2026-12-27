import { useCallback, useEffect, useRef, useState } from "react";
import "./pm.css";
import HomeLogo from "./HomeLogo";
import HarnessIcon from "./HarnessIcon";
import PMProjectOverview from "./PMProjectOverview";
import PMImpactPlans from "./PMImpactPlans";
import PMMemberInbox from "./PMMemberInbox";
import PMCoordinationChecks from "./PMCoordinationChecks";
import PMBackupStatus from "./PMBackupStatus";
import PMKnowledge from "./PMKnowledge";
import PMDelivery from "./PMDelivery";
import PMTaskSearch from "./PMTaskSearch";
import PMHandoffBrief from "./PMHandoffBrief";
import PMTaskContext from "./PMTaskContext";
import PMExecutionPanel from "./PMExecutionPanel";

const workspaces = {
  overview:"项目概览", tasks:"任务工作台", inbox:"协作收件箱", knowledge:"规则与知识", delivery:"成果与交付", settings:"成员与运行设置"
};

const workspaceIcons = { overview:"dashboard", tasks:"form", inbox:"bell", knowledge:"doc", delivery:"artifact", settings:"settings" };

const labels = {
  "coordination.review": "评审变更检查",
  "rule.decide": "确认项目规则",
  "task.read": "查看成果",
  "comment.write": "发表评论",
  "history.read": "阅读完整历史",
  "history.manage": "审批历史加入",
  "task.execute": "发出执行指令",
  "task.stop": "停止执行",
  "approval.decide": "审批执行",
  "task.create": "创建任务",
  "member.manage": "管理成员权限",
  "connection.manage": "管理连接",
  "project.read": "查看项目",
};
const errors = {
  TASK_CONNECTION_BOUND: "原会话已绑定执行连接，请使用原连接续做。",
  TASK_REVISION_CONFLICT: "任务执行状态已更新，请查看最新状态后重试。",
  TASK_QUEUE_FULL: "当前任务已有 10 条等待指令，请等待完成或取消部分排队。",
  BATCH_LIMIT_OR_SCOPE_DENIED: "本批执行额度已达到上限，或指令超出已授权范围。",
  BATCH_LEDGER_OR_RESULT_UNKNOWN: "批次余额或执行结果待确认，已暂停新增请求。",
  HANDOFF_REQUIRES_STOP_AND_CHECKPOINT: "请先停止原执行并保存现场，再接手任务。",
  EXECUTION_UNAVAILABLE_OR_UNRESOLVED: "执行暂不可用或结果尚未确认，请查回原执行。",
  FORBIDDEN: "你当前没有这项权限。",
  NOT_FOUND: "此内容不可用，或你已失去访问权限。",
  REVISION_CONFLICT: "内容已更新，请查看最新状态后重试。",
  CONNECTION_UNAVAILABLE: "连接当前不可用，请联系连接所有者。",
  FULL_HISTORY_ACK_REQUIRED: "请先确认完整历史的访问范围。",
  IDENTITY_REQUIRED: "请通过团队身份入口重新登录。",
};

export default function PMApp() {
  const [me, setMe] = useState(null),
    [projects, setProjects] = useState([]),
    [project, setProject] = useState(() => new URLSearchParams(location.search).get("project") || "");
  const [issues, setIssues] = useState([]),
    [selected, setSelected] = useState(() => new URLSearchParams(location.search).get("issue") || "");
  const [executionEnabled, setExecutionEnabled] = useState(false);
  const [caps, setCaps] = useState(null),
    [history, setHistory] = useState(null),
    [requests, setRequests] = useState([]),
    [connections, setConnections] = useState([]);
  const [grants, setGrants] = useState([]);
  const [comments, setComments] = useState([]);
  const [streamVersion, setStreamVersion] = useState(0);
  const permissionEpoch = useRef(0);
  const [error, setError] = useState(""),
    [notice, setNotice] = useState(""),
    [busy, setBusy] = useState(false),
    [ack, setAck] = useState(false);
  const csrf = useRef("");
  const projectDirectoryRevision = useRef(0);
  const api = useCallback(async (path, body) => {
    const response = await fetch(`/api/pm/v1${path}`, {
      credentials: "same-origin",
      cache: "no-store",
      ...(body
        ? {
            method: "POST",
            headers: {
              "Content-Type": "application/json",
              "Idempotency-Key": crypto.randomUUID(),
              "X-CSRF-Token": csrf.current,
            },
            body: JSON.stringify(body),
          }
        : {}),
    });
    const data = await response.json();
    if (!response.ok) {
      if (response.status === 401) {
        permissionEpoch.current++;
        setMe(null);
        setHistory(null);
        setIssues([]);
      }
      const failure = new Error(
        errors[data.error?.code] ||
          `操作未完成（${data.error?.code || response.status}）`,
      );
      failure.code = data.error?.code;
      failure.status = response.status;
      throw failure;
    }
    return data.data;
  }, []);
  const [area, setArea] = useState(() => {
    const q = new URLSearchParams(location.search);
    const view = q.get("view");
    if(view==="settings") return view;
    if(q.get("issue")) return "tasks";
    return Object.hasOwn(workspaces,view) || view==="records" ? view : "overview";
  });
  const [agentEntry,setAgentEntry] = useState(() => new URLSearchParams(location.search).get("agent")==="1");
  const agentView = agentEntry && area==="inbox";
  const [focusBundle,setFocusBundle] = useState(()=>{
    const q=new URLSearchParams(location.search);
    return q.get("view")==="delivery" && q.get("decision") && q.get("bundle") ? {decision:q.get("decision"),bundle:q.get("bundle")} : null;
  });
  const [focusDecision,setFocusDecision] = useState(()=>{
    const q = new URLSearchParams(location.search);
    return q.get("issue") && q.get("decision") && q.get("view")==="tasks" ? {id:q.get("decision")} : null;
  });
  const [recordsLoaded,setRecordsLoaded]=useState(false);
  const projectRecords = area === "records";
  const locationKey = project+":"+area+":"+selected;
  const activeLocation = useRef(locationKey);
  activeLocation.current = locationKey;
  const refresh = useCallback(async () => {
    const epoch = permissionEpoch.current;
    const p = await api("/projects");
    const needsRecords = !!project && (!!selected || area === "tasks" || area === "settings" || projectRecords);
    const data = needsRecords ? await api(`/projects/${project}/issues`) : null;
    const joined = needsRecords
      ? await api(`/projects/${project}/history-requests`)
      : [];
    const links = needsRecords
      ? (await api(`/projects/${project}/connections`)).items
      : [];
    const visible = selected && data?.items.some((x) => x.id === selected);
    const nextCaps = visible
      ? await api(`/me/capabilities?issue_id=${selected}`)
      : null;
    const nextGrants = nextCaps?.capabilities.includes("member.manage")
      ? await api(`/projects/${project}/grants`)
      : [];
    const nextComments = visible
      ? await api(`/issues/${selected}/comments`)
      : [];
    if (epoch !== permissionEpoch.current || activeLocation.current!==locationKey) return;
    setProjects(p.items);
    projectDirectoryRevision.current = p.revision;
    setIssues(data?.items || []);
    setRecordsLoaded(!!data);
    setRequests(joined);
    setConnections(links);
    setCaps(nextCaps);
    setGrants(nextGrants);
    setComments(nextComments);
    if (!nextCaps?.capabilities.includes("history.read")) setHistory(null);
    if (!visible) setSelected("");
  }, [api, project, selected, area, projectRecords, locationKey]);
  useEffect(() => {
    api("/me")
      .then((x) => {
        setMe(x.subject);
        setExecutionEnabled(!!x.execution_enabled);
        csrf.current = x.csrf_token;
      })
      .catch((e) => setError(e.message));
  }, [api]);
  useEffect(() => {
    if (!me) return;
    let active=true,timer;
    async function load(){
      try {await refresh();}
      catch(e){
        if(active){
          setError(e.message);setHistory(null);setIssues([]);setCaps(null);setGrants([]);setRequests([]);setConnections([]);setComments([]);
          setRecordsLoaded(false);
        }
      } finally {
        if(active && ["settings","tasks","records"].includes(area))timer=window.setTimeout(load,2500);
      }
    }
    load();
    return ()=>{active=false;window.clearTimeout(timer);};
  }, [me, refresh,area]);
  useEffect(() => {
    if (!selected || !me) return;
    const stream = new EventSource(`/api/pm/v1/issues/${selected}/events`);
    const changed = () => {
      permissionEpoch.current++;
      stream.close();
      setHistory(null);
      setCaps(null);
      setNotice("访问权限已更新，正在重新核对。");
      refresh()
        .then(() => {
          setNotice((current) =>
            current === "访问权限已更新，正在重新核对。" ? "" : current,
          );
          setStreamVersion((v) => v + 1);
        })
        .catch((e) => {
          setError(e.message);
          setIssues([]);
        });
    };
    stream.addEventListener("access_changed", changed);
    stream.onerror = () => {
      permissionEpoch.current++;
      stream.close();
      setHistory(null);
      setCaps(null);
      setNotice("连接中断，请刷新以重新核对访问权限。");
    };
    return () => stream.close();
  }, [me, selected, refresh, streamVersion]);
  const run = async (action) => {
    permissionEpoch.current++;
    setHistory(null);
    setError("");
    setNotice("");
    setBusy(true);
    try {
      await action();
      setHistory(null);
      await refresh();
      setNotice("已保存。");
    } catch (e) {
      setError(e.message);
      setHistory(null);
      await refresh().catch(() => {});
    } finally {
      setBusy(false);
    }
  };
  useEffect(() => {
    const url = new URL(location.href);
    if (project) url.searchParams.set("project", project); else url.searchParams.delete("project");
    if (selected) url.searchParams.set("issue", selected); else url.searchParams.delete("issue");
    for(const field of ["decision","bundle"]) {
      if(area==="delivery" && focusBundle) url.searchParams.set(field,focusBundle[field]);
      else if(field==="decision" && area==="tasks" && selected && focusDecision) url.searchParams.set(field,focusDecision.id);
      else url.searchParams.delete(field);
    }
    if (project && area !== "overview") url.searchParams.set("view",area); else url.searchParams.delete("view");
    if (!agentView) url.searchParams.delete("agent");
    window.history.replaceState(null, "", url);
  }, [project, selected, area, focusBundle, focusDecision, agentView]);
  const [refreshKey, setRefreshKey] = useState(0);
  function openDecision(issue,decision) {
    if (area !== "tasks" || selected !== issue) openTask(issue);
    setFocusDecision({id:decision});
  }
  function openTask(id, destination = id ? "tasks" : "overview") {
    if (id && destination === "tasks" && !selected) lastTaskList.current = area;
    closeDrawer();
    permissionEpoch.current++;
    setAgentEntry(destination === "inbox");
    setArea(destination);
    setFocusBundle(null);
    setFocusDecision(null);
    setRecordsLoaded(false);
    setPlan(null);
    setSelected(id);
    setIssues([]);
    setRequests([]);
    setConnections([]);
    setGrants([]);
    setComments([]);
    setHistory(null);
    setCaps(null);
    setAck(false);
    setError("");
    setNotice("");
  }
  const [sidebarOpen, setSidebarOpen] = useState(() => !window.matchMedia("(max-width: 760px)").matches);
  const main = useRef(null);
  const toggle = useRef(null);
  const lastTaskList = useRef("tasks");
  useEffect(() => {
    const media = window.matchMedia("(max-width: 760px)");
    const adjust = () => setSidebarOpen(!media.matches);
    media.addEventListener("change", adjust);
    return () => media.removeEventListener("change", adjust);
  }, []);
  useEffect(() => { main.current?.scrollTo(0,0); }, [locationKey]);
  function closeDrawer() {
    if (window.matchMedia("(max-width: 760px)").matches) {
      setSidebarOpen(false);
      toggle.current?.focus();
    }
  }
  const overview = !!project && area === "overview";
  const [plan, setPlan] = useState(null);
  const current = issues.find((x) => x.id === selected),
    p = projects.find((x) => x.id === project);
  const can = (capability) => caps?.capabilities.includes(capability);
  const mutate = (path, data = {}) =>
    api(path, { expected_revision: p?.revision ?? 0, ...data });
  const values = (event) => {
    event.preventDefault();
    return Object.fromEntries(new FormData(event.currentTarget));
  };
  return (
    <div className="pm-shell pm-workbench pm-client" data-sidebar={sidebarOpen ? "open" : "closed"}
      onKeyDown={e => { if (e.key === "Escape" && sidebarOpen && !e.defaultPrevented) closeDrawer(); }}>
      {sidebarOpen && <button className="pm-drawer-backdrop" aria-label="关闭项目导航" onClick={closeDrawer}/>}
      <aside id="pm-navigation" className="pm-sidebar" aria-label="项目导航" hidden={!sidebarOpen}>
        <div className="pm-brand"><HomeLogo size={22}/><strong>MeldLoop</strong>
          <button className="pm-icon" title="收起项目导航" aria-label="收起项目导航" onClick={() => {setSidebarOpen(false); window.requestAnimationFrame(() => toggle.current?.focus());}}><HarnessIcon name="panel-left" size={17}/></button>
        </div>
        {me && (
          <>
            <label className="pm-group-title" htmlFor="pm-project">当前项目</label>
            <div className="pm-project-picker"><HarnessIcon name="folder" size={16} interactive={false}/>
            <select
              id="pm-project"
              data-native=""
              value={project}
              onChange={(e) => {
                permissionEpoch.current++;
                closeDrawer();
                setProject(e.target.value);
                setRecordsLoaded(false);
                setFocusBundle(null);
                setFocusDecision(null);
                setPlan(null);
                setIssues([]);
                setAgentEntry(false);
                setArea("overview");
                setError("");
                setNotice("");
                setSelected("");
                setHistory(null);
                setCaps(null);
              }}
            >
              <option value="">选择项目</option>
              {projects.map((x) => (
                <option key={x.id} value={x.id}>
                  {x.name}
                </option>
              ))}
            </select><HarnessIcon name="chevron-down" size={13} interactive={false}/></div>
            {project && <nav className="pm-side-links" aria-label="项目工作区">
              {Object.entries(workspaces).map(([key,label])=>
                <button key={key} aria-current={area===key ? "page" : undefined} onClick={()=>{if(area!==key || selected || focusBundle)openTask("",key); else closeDrawer();}}><HarnessIcon name={workspaceIcons[key]} size={17}/><span>{label}</span></button>)}
            </nav>}
            <details className="pm-member-controls"><summary><HarnessIcon name="users" size={16}/>成员与项目设置</summary>
            <div className="pm-person">
              <strong>{me.display_name || "团队成员"}</strong>
              <small>成员编号</small>
              <code>{me.id}</code>
            </div>
            <form
              onSubmit={(e) => {
                const data = values(e);
                run(() =>
                  api("/projects", {
                    name: data.name,
                    expected_revision: projectDirectoryRevision.current,
                  }),
                );
              }}
            >
              <label htmlFor="pm-name">新建项目</label>
              <div className="pm-inline">
                <input
                  id="pm-name"
                  name="name"
                  required
                  maxLength={255}
                  placeholder="项目名称"
                />
                <button disabled={busy}>创建</button>
              </div>
            </form>
            </details>
            {((area==="tasks" && selected) || projectRecords) && <nav className="pm-issue-links" aria-label="任务">
              {issues.map((x) => (
                <button
                  key={x.id}
                  className={x.id === selected ? "selected" : ""}
                  onClick={() => { if (x.id !== selected) openTask(x.id); }}
                >
                  {x.title}
                  <small>{x.status}</small>
                </button>
              ))}
            </nav>}
          </>
        )}
      </aside>
      <main className="pm-main" ref={main}>
        <div className="pm-toolbar">
          {!sidebarOpen && <button ref={toggle} className="pm-icon" onClick={() => setSidebarOpen(true)} aria-controls="pm-navigation" aria-expanded={false} aria-label="展开项目导航" title="展开项目导航"><HarnessIcon name="panel-left" size={17}/></button>}
          <span className="pm-module"><HarnessIcon name="users" size={16}/>项目协调</span>
          {p && <><HarnessIcon name="chevron-right" size={12}/><button className="pm-crumb" onClick={() => openTask("", "overview")}>{p.name}</button></>}
          {selected && area === "tasks" && <button className="pm-task-back" onClick={() => openTask("", lastTaskList.current)}><HarnessIcon name="arrow-left" size={14}/>返回{workspaces[lastTaskList.current] || "任务列表"}</button>}
        </div>
        <header>
          <div>
            <h1>{(agentView && "项目协调 Agent") || (area==="tasks" && current?.title) || (projectRecords ? "项目协作记录" : project && workspaces[area]) || "团队访问权限"}</h1>
          </div>
          <button
            disabled={!me || busy}
            onClick={() => { setRefreshKey(n => n + 1); refresh().catch((e) => setError(e.message)); }}
          >
            <HarnessIcon name="refresh" size={15}/>刷新
          </button>
        </header>
        {me && project && area==="tasks" && !selected && <PMTaskSearch key={project} api={api}
          openMatch={match => { setProject(match.project_id); openTask(match.id); }}/>}
        {error && (
          <div className="pm-message error" role="alert">
            {error}
          </div>
        )}
        {notice && (
          <div className="pm-message" role="status">
            {notice}
          </div>
        )}
        {!me ? (
          <section className="pm-empty">
            <h2>使用团队身份登录</h2>
            <p>请从团队身份入口打开工作台，登录后可查看获授权的项目和任务。</p>
          </section>
        ) : !project ? (
          <section className="pm-empty">
            <h2>选择一个项目</h2>
            <p>
              成果、完整历史和执行权限分别管理。这里只显示你当前有权访问的内容。
            </p>
          </section>
        ) : overview ? (
          <PMProjectOverview key={project} project={project} api={api} openTask={openTask} openDecision={openDecision} refreshKey={refreshKey}/>
        ) : area==="inbox" ? (
          <PMProjectOverview key={"inbox:"+project} project={project} api={api} openTask={openTask} openDecision={openDecision} refreshKey={refreshKey} assignmentsOnly inboxFirst={agentView} renderInbox={snapshot=>p && <>
            {snapshot.can_review && <PMCoordinationChecks project={project} issues={snapshot.tasks} api={api} epoch={permissionEpoch}
              revision={p.revision} canDecide={snapshot.can_decide} onDecision={refresh} initiallyOpen={agentView}/>}
            {agentView && !snapshot.can_review && <p>当前项目的变更检查仅向获授权的评审者开放。</p>}
            <PMMemberInbox project={p} api={api} epoch={permissionEpoch} refresh={refresh} canReview={snapshot.can_review}/>
          </>}/>
        ) : area==="knowledge" ? (
          <PMKnowledge key={project} project={project} api={api} refreshKey={refreshKey} openBundle={(decision,bundle)=>{openTask("","delivery");setFocusBundle({decision,bundle});}}/>
        ) : area==="delivery" ? (
          p && <PMDelivery key={project} project={p} api={api} refresh={refresh} focus={focusBundle} refreshKey={refreshKey}/>
        ) : !recordsLoaded ? (
          !error && <p role="status">正在读取项目资料…</p>
        ) : area==="tasks" && !selected && issues.length ? (
          <section className="ov-content">
            {p?.can_create && <details className="pm-panel"><summary>创建任务</summary><form onSubmit={e=>{const data=values(e);run(()=>mutate("/projects/"+project+"/issues",data));}}>
              <label>任务名称<input name="title" required maxLength={512}/></label><button disabled={busy}>保存任务</button></form></details>}
            <nav className="ov-tasks" aria-label="可查看的项目任务">{issues.map(i=>
            <button key={i.id} onClick={()=>openTask(i.id)}><strong>{i.title}</strong><span>打开任务 →</span></button>)}</nav></section>
        ) : (
          <>
            {area==="settings" && <PMBackupStatus key={project} project={project} api={api}/>}
            {area==="settings" && <section className="pm-panel"><h2>任务访问权限</h2>
              <label>选择要管理的任务<select value={selected} onChange={e=>openTask(e.target.value,"settings")}><option value="">选择任务</option>
                {issues.map(i=><option key={i.id} value={i.id}>{i.title}</option>)}</select></label>
              {!selected && <p>选择任务可查看历史访问、申请记录和授权。</p>}
            </section>}
            {area!=="settings" && <section className="pm-panel">
              <h2>任务成果</h2>
              {current ? (
                <>
                  <p className="pm-output">
                    {current.output || "尚未提交成果。"}
                  </p>
                  <div className="pm-capabilities">
                    {caps?.capabilities.map((x) => (
                      <span key={x}>{labels[x] || x}</span>
                    ))}
                  </div>
                </>
              ) : (
                <p>从左侧选择任务，查看成果和访问范围。</p>
              )}
              {can("task.create") && (
                <form
                  className="pm-grid-form"
                  onSubmit={(e) => {
                    const data = values(e);
                    run(() => mutate(`/projects/${project}/issues`, data));
                  }}
                >
                  <label>
                    任务名称
                    <input name="title" required maxLength={512} />
                  </label>
                  <label>
                    成果说明
                    <input name="output" maxLength={16000} />
                  </label>
                  <button disabled={busy}>创建任务</button>
                </form>
              )}
              {!issues.length && p?.can_create && (
                <form
                  className="pm-grid-form"
                  onSubmit={(e) => {
                    const data = values(e);
                    run(() => mutate(`/projects/${project}/issues`, data));
                  }}
                >
                  <label>
                    首个任务
                    <input name="title" required maxLength={512} />
                  </label>
                  <button disabled={busy}>创建任务</button>
                </form>
              )}
            </section>}
            {area!=="settings" && current && caps && p && <PMHandoffBrief key={"handoff:"+selected} issue={selected} api={api} revision={p.revision} me={me.id} canExecute={can("task.execute")} openTask={openTask} openDecision={openDecision}/>}
            {area!=="settings" && p && <PMImpactPlans key={p.id+":"+selected+":"+permissionEpoch.current} project={p} issue={selected} focus={focusDecision} issues={issues} me={me.id} api={api} refresh={refresh} canReview={can("rule.decide") && can("coordination.review")} epoch={permissionEpoch}/>}
            {area!=="settings" && p && <PMMemberInbox key={p.id + ":" + p.auth_revision + ":" + permissionEpoch.current} project={p} api={api} epoch={permissionEpoch} canReview={can("coordination.review")} refresh={refresh}/>}
            {area!=="settings" && current && caps && p && <PMTaskContext key={"context:"+current.id} issue={current.id} project={p} issues={issues} api={api} caps={caps.capabilities} refresh={refresh} onPlan={setPlan} epoch={permissionEpoch}/>}
            {area!=="settings" && current && p && caps?.capabilities.includes("coordination.review") && <PMCoordinationChecks key={"checks:"+current.id} issue={current.id} issues={issues} api={api} canDecide={can("rule.decide")} onDecision={refresh} revision={p.revision} epoch={permissionEpoch}/>}
            {area!=="settings" && current && executionEnabled && caps && <PMExecutionPanel plan={plan?.input.issue_id === selected ? plan : null}
              key={selected} issue={selected} me={me} api={api} capabilities={caps.capabilities}
              connections={connections} permissionEpoch={permissionEpoch}
            />}
            {current && (
              <section className="pm-panel">
                <h2>完整历史</h2>
                <p>
                  获准加入后，可阅读这条任务的全部既有对话。执行和审批仍需单独授权。
                </p>
                {can("history.read") ? (
                  <>
                    <button
                      onClick={() => {
                        const epoch = permissionEpoch.current;
                        api(`/issues/${selected}/history`)
                          .then((x) => {
                            if (epoch === permissionEpoch.current)
                              setHistory(x.messages);
                          })
                          .catch((e) => {
                            setHistory(null);
                            setError(e.message);
                          });
                      }}
                    >
                      查看完整历史
                    </button>
                    {history && (
                      <div className="pm-history">
                        {history.length ? (
                          history.map((m, i) => (
                            <article key={i}>
                              <strong>{m.role}</strong>
                              <p>{m.content}</p>
                            </article>
                          ))
                        ) : (
                          <p>暂无历史消息。</p>
                        )}
                      </div>
                    )}
                  </>
                ) : (
                  <>
                    <label className="pm-check">
                      <input
                        type="checkbox"
                        checked={ack}
                        onChange={(e) => setAck(e.target.checked)}
                      />
                      我理解获准后将能阅读全部既有历史。
                    </label>
                    <button
                      disabled={!ack || busy}
                      onClick={() =>
                        run(() =>
                          mutate(`/issues/${selected}/history-requests`, {
                            acknowledge_full_history: true,
                          }),
                        )
                      }
                    >
                      申请加入完整历史
                    </button>
                  </>
                )}
                {requests
                  .filter((x) => x.issue_id === selected)
                  .map((x) => (
                    <div className="pm-request" key={x.id}>
                      <span>
                        {x.subject_id === me.id
                          ? "我的申请"
                          : `成员 ${x.subject_id.slice(0, 8)}`}{" "}
                        ·{" "}
                        {
                          {
                            pending: "待审批",
                            approved: "已批准",
                            rejected: "已拒绝",
                          }[x.state]
                        }
                      </span>
                      {can("history.manage") &&
                        x.state === "pending" &&
                        x.subject_id !== me.id && (
                          <div>
                            <button
                              disabled={busy}
                              onClick={() =>
                                run(() =>
                                  mutate(
                                    `/history-requests/${x.id}/decisions`,
                                    { decision: "approved" },
                                  ),
                                )
                              }
                            >
                              批准
                            </button>
                            <button
                              disabled={busy}
                              onClick={() =>
                                run(() =>
                                  mutate(
                                    `/history-requests/${x.id}/decisions`,
                                    { decision: "rejected" },
                                  ),
                                )
                              }
                            >
                              拒绝
                            </button>
                          </div>
                        )}
                    </div>
                  ))}
              </section>
            )}
            {area!=="settings" && current && comments.length > 0 && (
              <section className="pm-panel">
                <h2>任务评论</h2>
                {comments.map((comment) => (
                  <article key={comment.id}>
                    <p>{comment.body}</p>
                  </article>
                ))}
              </section>
            )}
            {area!=="settings" && can("comment.write") && (
              <section className="pm-panel">
                <h2>发表评论</h2>
                <p>评论会保存在任务中。评论不会启动模型或工具执行。</p>
                <form
                  onSubmit={(e) => {
                    const data = values(e);
                    run(() => mutate(`/issues/${selected}/comments`, data));
                  }}
                >
                  <label htmlFor="pm-comment">评论内容</label>
                  <textarea
                    id="pm-comment"
                    name="text"
                    required
                    maxLength={12000}
                  />
                  <button disabled={busy}>保存评论</button>
                </form>
              </section>
            )}
            {current && can("member.manage") && (
              <section className="pm-panel">
                <h2>任务参与人</h2>
                <form className="pm-grid-form" onSubmit={e=>{
                  const data=values(e);
                  run(()=>mutate("/issues/"+selected+"/participation",data));
                }}>
                  <label>成员编号<input name="subject_id" required/></label>
                  <label>参与关系<select name="decision"><option value="assign">参与此任务</option><option value="remove">退出此任务</option></select></label>
                  <button disabled={busy}>保存参与关系</button>
                </form>
                <h2>授权成员</h2>
                <form
                  className="pm-grid-form"
                  onSubmit={(e) => {
                    const data = values(e);
                    run(() =>
                      mutate("/grants", {
                        ...data,
                        project_id: project,
                        resource: selected,
                      }),
                    );
                  }}
                >
                  <label>
                    成员编号
                    <input name="subject_id" required />
                  </label>
                  <label>
                    能力
                    <select name="capability">
                      <option value="task.read">查看成果</option>
                      <option value="comment.write">发表评论</option>
                      <option value="task.execute">发出执行指令</option>
                      <option value="task.stop">停止执行</option>
                      <option value="approval.decide">审批执行</option>
                    </select>
                  </label>
                  <button disabled={busy}>保存授权</button>
                </form>
                <div aria-label="当前任务授权">
                  {grants
                    .filter(
                      (g) => g.resource === selected && g.state === "active",
                    )
                    .map((g) => (
                      <div className="pm-request" key={g.id}>
                        <span>
                          {g.subject_id === me.id
                            ? "我"
                            : `成员 ${g.subject_id.slice(0, 8)}`}{" "}
                          · {labels[g.capability] || g.capability}
                        </span>
                        <button
                          aria-label={`撤销 ${g.subject_id.slice(0, 8)} 的${labels[g.capability] || g.capability}`}
                          disabled={
                            busy ||
                            (g.capability.startsWith("history.") &&
                              !can("history.manage"))
                          }
                          onClick={() =>
                            run(() => mutate(`/grants/${g.id}/revoke`))
                          }
                        >
                          撤销
                        </button>
                      </div>
                    ))}
                </div>
              </section>
            )}
            <section className="pm-panel">
              <h2>可用连接</h2>
              <p>
                连接使用权与任务权限分别核对。连接不可用时不会自动切换到他人的账号。
              </p>
              {connections.length ? (
                connections.map((x) => (
                  <div className="pm-connection" key={x.id}>
                    <strong>{x.name}</strong>
                    <span>
                      {x.kind === "personal" ? "个人连接" : "团队连接"}
                    </span>
                    {x.owner_id === me.id && (
                      <form
                        className="pm-inline"
                        onSubmit={(e) => {
                          const data = values(e);
                          run(() =>
                            mutate(`/connections/${x.id}/grants`, {
                              ...data,
                              purpose: "execution",
                            }),
                          );
                        }}
                      >
                        <input
                          aria-label={`授权使用 ${x.name} 的成员编号`}
                          name="subject_id"
                          placeholder="成员编号"
                          required
                        />
                        <button disabled={busy}>授权使用</button>
                      </form>
                    )}
                  </div>
                ))
              ) : (
                <p>当前没有已授权连接。</p>
              )}
            </section>
          </>
        )}
      </main>
    </div>
  );
}
