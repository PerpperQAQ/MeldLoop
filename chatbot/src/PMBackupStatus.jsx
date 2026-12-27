import {useCallback} from "react";
import {useProjectSnapshot} from "./useProjectSnapshot";

const labels = {
  current: "最近的备份在一小时以内",
  overdue: "可恢复的数据已落后一小时以上",
  unverified: "尚无已验证的备份",
  unknown: "暂时无法核实备份状态",
};

export default function PMBackupStatus({api, project}) {
  const read = useCallback(async path => {
    try { return await api(path); }
    catch (error) {
      if (error.status === 403 || error.status === 404) return null;
      throw error;
    }
  }, [api]);
  const {data, error} = useProjectSnapshot(read, `/projects/${project}/backup-status`, project);
  if (!data && !error) return null;
  const point = data?.last_verified;
  return <section className="pm-panel" aria-label="项目备份">
    <h2>项目备份</h2><strong>{labels[data?.freshness] || labels.unknown}</strong>
    {data?.phase === "failed" && <p role="alert">最近一次备份失败。</p>}
    {data?.phase === "delayed" && <p role="alert">本次备份超过一小时仍未完成验证。</p>}
    {data?.phase === "running" && <p>本次备份等待验证。</p>}
    {point && <dl>
      <dt>可恢复到</dt><dd>{new Date(point.captured_at).toLocaleString()}</dd>
      <dt>机外副本验证时间</dt><dd>{new Date(point.verified_at).toLocaleString()}</dd>
      <dt>覆盖范围</dt><dd>{point.scope === "live_read_only" ? "运行中任务的代码、执行记录、项目数据库与预算账本（只读恢复）" : "已结束任务的代码、执行记录、项目数据库与预算账本"}</dd>
    </dl>}
  </section>;
}
