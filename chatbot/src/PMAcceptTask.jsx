import { useRef, useState } from "react";

export default function PMAcceptTask({ api, item, revision, reload }) {
  const sending = useRef(false);
  const [status, setStatus] = useState("ready");
  const [error, setError] = useState("");

  async function accept() {
    if (sending.current) return;
    sending.current = true;
    setError("");
    setStatus("sending");
    try {
      await api("/impact-items/" + item, { decision: "acknowledge", expected_revision: revision });
      setStatus("accepted");
    } catch (e) {
      setError(e.message);
      setStatus("ready");
      sending.current = false;
    } finally {
      reload();
    }
  }

  return <>
    <button type="button" className="ov-primary pm-accept-task" disabled={status !== "ready"} onClick={accept}>
      {status === "accepted" ? "已接收" : status === "sending" ? "正在接收…" : "接收适配任务"}
    </button>
    {error && <span role="alert">{error}</span>}
  </>;
}
