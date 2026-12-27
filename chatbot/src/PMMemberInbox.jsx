import { useEffect, useRef, useState } from "react";

export default function PMMemberInbox({ project, api, epoch, canReview, refresh }) {
  const [inbox, setInbox] = useState(null);
  const [detail, setDetail] = useState(null);
  const [policy, setPolicy] = useState(null);
  const [error, setError] = useState("");
  const [syncError, setSyncError] = useState(false);
  const [busy, setBusy] = useState(false);
  const token = useRef(0);
  const base = `/projects/${project.id}`;
  useEffect(() => {
    let live = true, timer;
    async function sync() {
      const stamp = epoch.current;
      try {
        const next = await api(base + "/reminders/sync", {});
        if (live && epoch.current === stamp) {
          setSyncError(false);
          setInbox(next);
          setDetail(d => next.items.some(x => x.id === d?.id) ? d : null);
        }
      } catch {
        if (live) { setInbox(null); setDetail(null); setSyncError(true); }
      } finally { if (live) timer = window.setTimeout(sync, 2500); }
    }
    sync();
    return () => { live = false; token.current++; window.clearTimeout(timer); };
  }, [api, base, epoch, project.auth_revision]);
  useEffect(() => {
    let live = true;
    if (canReview) api(base + "/reminder-policy").then(v => { if (live) setPolicy(v); })
      .catch(() => { if (live) setPolicy(null); });
    return () => { live = false; };
  }, [api, base, canReview, project.revision]);
  async function open(id) {
    const version = ++token.current;
    const stamp = epoch.current;
    setDetail(null); setError("");
    try {
      const v = await api(base + "/reminders/" + id);
      if (token.current === version && stamp === epoch.current) setDetail(v);
    } catch { if (token.current === version) { setInbox(null); setError("请重新核对访问权限。"); } }
  }
  async function review(event) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    setBusy(true); setError("");
    try {
      await api(base + "/reminder-policy", { kind:"stale_baseline", decision:policy.enabled?"disable":"enable",
        text:form.get("evidence"), expected_revision:project.revision });
      await refresh();
    } catch(e) { setError(e.message); } finally { setBusy(false); }
  }
  return <section className="pm-panel" aria-label="成员提醒">
    <h2>我的提醒{inbox ? `（${inbox.count}）` : ""}</h2>
    {syncError && <p role="status">正在重新核对提醒。</p>}
    {error && <p role="alert">{error}</p>}
    {inbox?.count === 0 && <p>当前没有待核对的基线提醒。</p>}
    {inbox?.items.map(x => <article key={x.id}>
      <p>{x.task} · {x.name} 已从 v{x.old_version} 更新至 v{x.new_version}</p>
      <button onClick={() => open(x.id)}>核对基线依据</button>
      {detail?.id === x.id && <div><p>选用的资料包 · {detail.context_id}</p>
        <p>任务选用 v{detail.previous.version} · {detail.previous.body}</p>
        <p>现行规则 v{detail.current.version} · {detail.current.body}</p>
        <p>请核对任务是否需要按新版规则调整。</p></div>}
    </article>)}
    {canReview && policy && <details><summary>主动提醒设置</summary>
      <p>任务基线过期 · {policy.enabled?"已开放":"待人工开放"}</p>
      <p>确认规则矛盾、显式接口不兼容 · 仅供评审</p>
      <form onSubmit={review}><label>评审依据<input name="evidence" required maxLength={80}/></label>
        <button disabled={busy}>{policy.enabled?"停用基线提醒":"开放基线提醒"}</button></form>
    </details>}
  </section>;
}
