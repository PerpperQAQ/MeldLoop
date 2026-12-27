import React, { useEffect, useState } from "react";

export const liveChapters = [
  {
    title: "成员接手",
    icon: "users",
    prompt: "把页面复核交给林澄。她打开工作台，能看到什么、下一步做什么？",
    actor: "林澄",
    role: "页面成员",
    answer: "我来接手页面复核。先读工作台给我的验收条件，再核对接口依据。",
    action: "handoff",
  },
  {
    title: "撤权与提醒",
    icon: "shield",
    prompt: "在基线提醒发出前，撤回林澄对接口依据的阅读权，再查她的收件箱。",
    actor: "MeldLoop",
    role: "成员收件箱",
    answer:
      "同一条提醒的投递结果和旧入口的访问结果如下。页面任务仍由林澄参与。",
    action: "revoke",
  },
  {
    title: "老板查审计",
    icon: "search",
    prompt: "切到老板视角。刚才是谁撤了谁的权限？能查回同一次操作吗？",
    actor: "MeldLoop",
    role: "企业审计",
    answer:
      "按刚才的操作编号查询企业审计，可以核对操作者、成员、权限变化和发生时间。",
    action: "audit",
  },
  {
    title: "运行两项任务",
    icon: "play",
    prompt: "同时启动预约 API 契约测试和页面换算测试，看看两个执行位。",
    actor: "MeldLoop",
    role: "本地验收执行器",
    answer: "两个执行位各领取一项本地检查，等你核对队列后再交付结果。",
    action: "running",
  },
  {
    title: "第三项排队",
    icon: "workflow",
    prompt: "这时再提交一次预约组合复验，它会占用第三个执行位吗？",
    actor: "MeldLoop",
    role: "任务队列",
    answer: "组合复验已提交。可以对照三条任务的状态，看第三项有没有开始。",
    action: "enqueue",
  },
  {
    title: "取消排队",
    icon: "check",
    prompt: "取消这条排队的组合复验，保留它的任务编号。",
    actor: "MeldLoop",
    role: "任务队列",
    answer:
      "取消回执已写入工作台。前两项检查交付结果，组合复验保留自己的记录。",
    action: "cancel",
  },
  {
    title: "重开核对",
    icon: "refresh",
    prompt: "重开演示客户端，再用同一编号核对取消记录。",
    actor: "MeldLoop",
    role: "重开读回",
    answer:
      "已从重新启动的本地服务读回任务记录。对照取消编号、时间和执行次数即可核实结果。",
    action: "reopen",
  },
];
export const phaseStage = {
  new: 4,
  handoff: 5,
  revoked: 7,
  running: 8,
  queued: 9,
  canceled: 10,
  reopening: 10,
  verified: 11,
};
export async function tourRequest(action) {
  const url = "/api/desktop/booking-tour";
  const res = await fetch(action ? url + "/" + action : url, {
    method: action ? "POST" : "GET",
    headers: action ? { "X-Booking-Demo": "1" } : {},
    cache: "no-store",
  });
  if (!res.ok) {
    const data = await res.json().catch(() => ({}));
    throw Error(
      data.error ||
        (res.status === 403
          ? "当前账号无权操作此演示。"
          : "无法连接本机演示服务。"),
    );
  }
  return res.json();
}
export async function readAudit(operation, signal) {
  const res = await fetch("/api/enterprise/audit", {
    cache: "no-store",
    signal,
  });
  if (!res.ok)
    throw Error(
      res.status === 403 ? "当前账号没有企业审计权限。" : "审计服务暂不可用。",
    );
  const row = (await res.json()).find(
    (e) =>
      e.source === "member" &&
      e.operation === operation &&
      e.capability === "task.read" &&
      e.after === "revoked",
  );
  if (!row) throw Error("企业审计还未读到这次撤权。");
  const names = await fetch("/api/enterprise/overview", {
    cache: "no-store",
    signal,
  });
  if (!names.ok) throw Error("企业报表权限已变更。");
  const { employees } = await names.json();
  const who = (id) =>
    employees.find((e) => String(e.id) === String(id))?.name || "账号待核实";
  return {
    ...row,
    actorName: who(row.companyActor),
    memberName: who(row.companyMember),
  };
}
function Audit({ operation }) {
  const [event, setEvent] = useState(null),
    [error, setError] = useState("");
  useEffect(() => {
    if (!operation) return;
    let closed = false,
      timer,
      controller;
    async function refresh() {
      clearTimeout(timer);
      controller?.abort();
      if (document.hidden) {
        setEvent(null);
        return;
      }
      const request = new AbortController();
      controller = request;
      try {
        const row = await readAudit(operation, request.signal);
        if (!closed && !request.signal.aborted) {
          setEvent(row);
          setError("");
        }
      } catch (e) {
        if (!closed && !request.signal.aborted) {
          setEvent(null);
          setError(e.message);
        }
      } finally {
        if (!closed && !request.signal.aborted)
          timer = setTimeout(refresh, 3500);
      }
    }
    refresh();
    document.addEventListener("visibilitychange", refresh);
    return () => {
      closed = true;
      clearTimeout(timer);
      controller?.abort();
      document.removeEventListener("visibilitychange", refresh);
    };
  }, [operation]);
  if (!event) return <p role="status">{error || "正在查找同一次撤权…"}</p>;
  return (
    <div className="bc-live-card bc-audit">
      <small>企业审计 · 预约服务</small>
      <b>
        {event.actorName}撤回{event.memberName}的接口阅读权
      </b>
      <span>查看任务成果 · 有效 → 已撤回</span>
      <span>
        {new Date(event.at).toLocaleString("zh-CN")} · 权限版本 {event.revision}
      </span>
      <details>
        <summary>核对操作编号与审计事件</summary>
        <code>{event.operation}</code>
        <code>{event.id}</code>
      </details>
      <a
        className="bc-link"
        href={`/?auditOperation=${encodeURIComponent(event.operation)}#/observability/enterprise`}
        target="_top"
      >
        打开企业总览核对原始记录 ›
      </a>
    </div>
  );
}
const labels = {
  running: "运行中",
  queued: "排队中",
  canceled: "已取消",
  success: "已完成",
  leased: "准备中",
  failed: "失败",
};
const titles = ["预约 API 契约测试", "预约页面换算测试", "预约组合复验"];
export function BookingLiveEvidence({ index, data, current }) {
  if (!data) return null;
  if (index === 5) {
    if (!data.handoff)
      return (
        <div className="bc-ledger">页面复核已分派 · 接口依据已受权限限制</div>
      );
    return (
      <div className="bc-live-card">
        <small>林澄的工作台 · 接手简报</small>
        <b>{data.handoff.goal}</b>
        <span>下一步 · {data.handoff.acceptance}</span>
        <span>可读依据 · {data.handoff.sources.join("、") || "暂无"}</span>
        <a
          className="bc-link"
          href={`/desktop/newcomer-sample?issue=${encodeURIComponent(data.handoff.issue)}`}
          target="_top"
        >
          以新成员身份打开工作台 ›
        </a>
      </div>
    );
  }
  if (index === 6)
    return (
      data.blocked && (
        <div className="bc-live-card">
          <small>成员端 · 投递检查</small>
          <b>提醒已拦截 · 未投递</b>
          <span>接口旧入口已拒绝访问，收件箱未出现该提醒。</span>
          <details>
            <summary>查看撤权操作编号</summary>
            <code>{data.operation}</code>
          </details>
        </div>
      )
    );
  if (index === 7)
    return current ? (
      <Audit operation={data.operation} />
    ) : (
      <span className="bc-ledger">企业审计 · 可回到本环节重新查询</span>
    );
  if (!current) return null;
  const tasks = data.tasks || [];
  return (
    <div className="bc-live-card bc-queue">
      <small>
        {index === 11
          ? "重开后从工作台读取"
          : "工作台执行队列 · 2 个本地执行位"}
      </small>
      {tasks.map((t, i) => (
        <div className="bc-task-line" key={t.id}>
          <span>{titles[i]}</span>
          <b data-state={t.status}>{labels[t.status] || t.status}</b>
        </div>
      ))}
      {tasks[2] && (
        <div className="bc-receipt">
          <small>组合复验任务</small>
          <code>{tasks[2].id}</code>
          <span>
            执行次数 {tasks[2].attempt}
            {tasks[2].completedAt
              ? " · 取消于 " +
                new Date(tasks[2].completedAt).toLocaleTimeString("zh-CN")
              : ""}
          </span>
        </div>
      )}
      {index === 11 && data.newProcess && (
        <b>重开核对通过 · 编号和取消时间一致</b>
      )}
    </div>
  );
}
