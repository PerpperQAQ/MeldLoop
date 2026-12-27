import { useCallback, useEffect, useRef, useState } from "react";

const checkpointUnavailable = "RESUME_CHECKPOINT_UNAVAILABLE";
const states = {
  queued: "等待执行", dispatching: "正在提交", running: "执行中",
  starting: "启动中", starting_turn: "准备续做", ready: "等待下一条指令",
  completed: "已完成", cancelled: "已取消", denied: "权限检查未通过",
  unknown: "状态待确认", stopped: "已停止", stopping: "正在停止",
  checkpointed: "现场已保存", contained: "已停止并保存现场", yielding: "正在保存现场",
};

export default function PMExecutionPanel({ issue, me, api, capabilities, connections, permissionEpoch, plan }) {
  const [task, setTask] = useState(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [uncertain, setUncertain] = useState(false);
  const [connection, setConnection] = useState("");
  const [text, setText] = useState("");
  const generation = useRef(0);
  const canRead = capabilities.includes("history.read");
  const canExecute = capabilities.includes("task.execute");
  const canStop = capabilities.includes("task.stop");
  const reload = useCallback(async () => {
    const epoch = permissionEpoch.current, version = generation.current;
    const result = await api(`/issues/${issue}/execution-task`);
    if (epoch === permissionEpoch.current && version === generation.current) {
      setTask(result);
      if (result.connection_id) setConnection(result.connection_id);
    }
  }, [api, issue, permissionEpoch]);
  useEffect(() => {
    generation.current++;
    setTask(null); setError(""); setUncertain(false); setText(""); setConnection("");
    if (!canRead) return;
    const version = generation.current;
    let reading = false;
    const read = async () => {
      if (reading) return;
      reading = true;
      try { await reload(); }
      catch (e) { if (version === generation.current) { setTask(null); setError(e.message); } }
      finally { reading = false; }
    };
    read();
    const timer = setInterval(read, 1500);
    return () => { clearInterval(timer); generation.current++; };
  }, [canRead, issue, reload]);
  const execution = task?.execution;
  const providerUnknown = execution?.failure_code === "BATCH_PROVIDER_RESULT_UNKNOWN";
  const unknown = providerUnknown || task?.commands.some((x) => x.state === "unknown") || (execution?.unknown && !execution?.contained);
  const handoff = execution && execution.subject_id !== me.id;
  const takeoverReady = !handoff || (execution.contained && execution.checkpoint_available);
  const perform = async (fn) => {
    setBusy(true); setError("");
    try { await fn(); await reload(); }
    catch (e) { setError(e.message); await reload().catch(() => {}); }
    finally { setBusy(false); }
  };
  return (
    <section className="pm-panel pm-execution" aria-label="任务执行现场">
      <div className="pm-execution-heading">
        <h2>任务执行现场</h2>
        {task && <span className="pm-execution-state" role="status">{states[execution?.state] || "尚未开始"}</span>}
      </div>
      {!canRead ? <p>继续任务会读取完整历史。请先获准加入完整历史，再提交执行指令。</p> : <>
        {error && <p className="pm-message error" role="alert">{error}</p>}
        {task && <>
          {execution && <div className="pm-execution-context">
            <span>当前操作者：{execution.subject_id === me.id ? "我" : `成员 ${execution.subject_id.slice(0, 8)}`}</span>
            <span>连接：{connections.find((x) => x.id === task.connection_id)?.name || "当前连接需重新授权"}</span>
            <span>会话：{execution.thread_id ? execution.thread_id.slice(0, 12) : "正在建立"}</span>
          </div>}
          {handoff && <p>{takeoverReady ? "原操作者已停止，现场已保存。你将使用同一连接和会话继续任务。" : "原操作者仍持有执行现场。停止并保存现场后，才可以接手。"}</p>}
          <div className="pm-execution-actions">
            {canStop && <button disabled={busy} onClick={() => perform(() => api(`/issues/${issue}/execution-stop`, {}))}>停止并保存现场</button>}
            {canStop && (unknown || uncertain || execution?.contained) && <button disabled={busy} onClick={() => perform(async () => {
              await api(`/issues/${issue}/execution-reconcile`, {}); setUncertain(false);
            })}>查回原执行</button>}
          </div>
          {(unknown || uncertain) && <p className="pm-message" role="status">{providerUnknown ? "本地执行已停止，但模型响应尚未确认。本批暂停新增指令，可查回原执行。" : "执行结果尚未确认。请查回原执行，确认前暂停提交新指令。"}</p>}
          {canExecute && <form onSubmit={(event) => {
            event.preventDefault();
            perform(async () => {
              try {
                await api(`/issues/${issue}/execution-commands`, {
                  expected_task_revision: task.revision, connection_id: task.connection_id || connection,
                  ...(plan ? { context_id: plan.id } : {}), text, takeover_from: handoff ? execution.id : "",
                });
                setText("");
              } catch (e) { if (!e.code || e.status >= 500) setUncertain(true); throw e; }
            });
          }}>
            <label htmlFor="pm-execution-connection">执行连接</label>
            <select id="pm-execution-connection" value={task.connection_id || connection} disabled={!!task.connection_id || busy} onChange={(e) => setConnection(e.target.value)} required>
              <option value="">选择已授权连接</option>
              {connections.map((x) => <option key={x.id} value={x.id}>{x.name}</option>)}
            </select>
            {plan && <p>已选资料包 · <code>{plan.input_hash.slice(0,12)}</code></p>}
            <label htmlFor="pm-execution-instruction">下一条执行指令</label>
            <textarea id="pm-execution-instruction" value={text} onChange={(e) => setText(e.target.value)} required maxLength={16000} placeholder="说明这一步要修改什么，以及如何检查结果。" />
            <button disabled={busy || unknown || uncertain || !takeoverReady || !(task.connection_id || connection)}>{handoff ? "接手并发送" : "加入执行队列"}</button>
          </form>}
          <div className="pm-execution-queue" aria-label="执行指令队列">
            <h3>执行指令</h3>
            {task.commands.length === 0 ? <p>尚未提交执行指令。</p> : task.commands.map((command) => <article key={command.id}>
              <div className="pm-execution-heading"><strong>{command.failure_code === checkpointUnavailable ? "无法恢复原会话" : states[command.state] || "状态待确认"}</strong><small>{new Date(command.created_at).toLocaleTimeString()}</small></div>
              <p>{command.text}</p>
              {command.context_id && <p>计划资料包 · <code>{command.planned_context_hash.slice(0,12)}</code> · 实际加载 · {command.loaded_context_hash?.slice(0,12) || "尚无回执"}</p>}
              <small>{command.subject_id === me.id ? "我" : `成员 ${command.subject_id.slice(0, 8)}`}</small>
              {command.failure_code === checkpointUnavailable && <p>原会话的恢复文件缺失或已变化。请恢复已验证的备份后再续做。</p>}
              {command.state === "denied" && command.failure_code !== checkpointUnavailable && <p>{command.failure_code?.startsWith("BATCH_") ? "本批额度已达到上限，或批次状态仍待确认，已停止新增请求。" : "任务、完整历史或连接权限已变化，请核对权限后重新安排。"}</p>}
              {command.state === "queued" && canStop && <button disabled={busy} onClick={() => perform(() => api(`/issues/${issue}/execution-commands/${command.id}/cancel`, { expected_task_revision: task.revision }))}>取消排队</button>}
            </article>)}
          </div>
          {execution?.turns.some((turn) => turn.output) && <details className="pm-native-results"><summary>查看执行结果与用量</summary>{execution.turns.map((turn, i) => <article key={turn.key || i}>
            <strong>第 {i + 1} 回合 · {states[turn.state] || "状态待确认"}</strong>
            <p>{turn.output || "尚无已确认输出。"}</p>
            <small>本回合请求预扣 {turn.provider_requests} 次；金额未知。</small>
          </article>)}</details>}
        </>}
      </>}
    </section>
  );
}
