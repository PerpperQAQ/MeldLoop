import { useEffect, useState } from "react";
import { useProjectSnapshot } from "./useProjectSnapshot";

function Matches({ query, api, openMatch }) {
  const { data, error } = useProjectSnapshot(api, "/task-search?q=" + encodeURIComponent(query));
  if (error) return <p role="alert">{error}</p>;
  if (!data) return <p role="status">正在查找任务…</p>;
  if (!data.items.length) return <p role="status">没有匹配的可见任务。</p>;
  return <>
    <nav className="ov-tasks" aria-label="跨项目搜索结果">
      {data.items.map(match => <button key={match.id} onClick={() => openMatch(match)}>
        <strong>{match.title}</strong><small>{match.project_name}</small><span aria-hidden="true">→</span>
      </button>)}
    </nav>
    {data.more && <p>已显示前 30 项，可输入更具体的名称。</p>}
  </>;
}

export default function PMTaskSearch({ api, openMatch }) {
  const [value, setValue] = useState("");
  const [submitted, setSubmitted] = useState("");
  const query = value.trim();
  useEffect(() => {
    const timer = setTimeout(() => setSubmitted(query), 250);
    return () => clearTimeout(timer);
  }, [query]);
  return <section className="pm-panel">
    <label>跨项目查找任务
      <input type="search" maxLength={128} value={value} placeholder="输入任务名、项目名或任务编号"
        onChange={event => setValue(event.target.value)}/>
    </label>
    {query && submitted === query && <Matches key={query} query={query} api={api} openMatch={openMatch}/>}
  </section>;
}
