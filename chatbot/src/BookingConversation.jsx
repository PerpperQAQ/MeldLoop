import React, { useEffect, useLayoutEffect, useRef, useState } from "react";
import HarnessIcon from "./HarnessIcon";
import HomeLogo from "./HomeLogo";
import ModelProviderIcon from "./ModelProviderIcon";
import { readThemePreference, resolveTheme } from "./theme";
import {
  liveChapters,
  phaseStage,
  tourRequest,
  readAudit,
  BookingLiveEvidence,
} from "./BookingLiveEvidence";
import "./booking-conversation.css";

const liveDemo =
  new URLSearchParams(location.search).get("bookingLive") === "1";
const autoLaunch =
  liveDemo && new URLSearchParams(location.search).get("bookingAuto") === "1";
const chapters = [
  {
    title: "拆分需求",
    icon: "workflow",
    prompt: "预约页要显示服务时长。请把接口和页面的工作分开，告诉我怎么验收。",
    actor: "Codex",
    role: "任务分工",
    answer:
      "我把需求拆成两项。接口负责给出服务时长，页面负责把它显示给预约人。我们用同一笔 180 秒的预约核对结果。",
  },
  {
    title: "核对分歧",
    icon: "search",
    prompt: "看一下两项任务的约定，为什么同一笔预约会显示成 180 分钟？",
    actor: "项目协调 Agent",
    role: "变更检查",
    answer:
      "两份规则对 duration 的单位理解不同。接口给出的 180 是秒，页面却把它直接当作分钟。请负责人确认在哪一侧换算。",
  },
  {
    title: "确认改法",
    icon: "check",
    prompt:
      "我确认：接口传秒，页面展示分钟，只在页面换算一次。请按这个决定继续。",
    actor: "Claude Code",
    role: "页面适配",
    answer:
      "收到。我会保留接口字段，把换算放在页面显示处。这样接口返回 180 秒，预约人就会看到 3 分钟。这个决定也会进入接手简报。",
  },
  {
    title: "验收成果",
    icon: "artifact",
    prompt: "把接口值和页面效果放在一起，让我验收。",
    actor: "Codex",
    role: "交付核对",
    answer:
      "固定交付样例的组合结果是 180 秒对应 3 分钟。你可以换一笔样例看页面如何显示，也可以打开固定版本，核对当时的预览和评审依据。",
  },
  {
    title: "查项目用量",
    icon: "dashboard",
    prompt: "从老板视角，怎么查员工做了什么、用掉多少 Token？",
    actor: "MeldLoop",
    role: "企业复盘",
    answer:
      "打开企业总览，选择员工「林澄」，就能分别看到她负责和参与的任务。再展开一项任务，可以核对进展、运行流水及模型用量。",
  },
  ...(liveDemo ? liveChapters : []),
];
const stageKey = "meldloop.bookingConversation.stage.v2";
function savedStage() {
  try {
    const n = Number(sessionStorage.getItem(stageKey));
    return Number.isInteger(n) && n >= 0 && n < chapters.length ? n : 0;
  } catch {
    return 0;
  }
}

const questions = [
  [
    /撤权|权限|审计|拦截/,
    "撤回一侧依据的阅读权后，工作台会在投递前拦住基线提醒。老板可以按同一个操作编号查询变更。",
  ],
  [
    /并发|队列|排队|取消|重开/,
    "两项本地验收占用执行位后，第三项排队。取消后用同一任务编号重开核对，执行次数应为零。",
  ],
  [
    /接手|新人|简报/,
    "新成员打开工作台，会在自己有权读取的任务下看到目标、确认的规则及下一步。用「查看新成员简报」可以切到这个身份。",
  ],
  [
    /依据|规则|单位|冲突|分歧|秒|分钟/,
    "API 把 duration 定义为秒，旧页面按分钟接收。两侧 v1 规则都能展开核对。样例采用在页面除以 60 的改法。",
  ],
  [
    /额度|用量|token|账单|老板/i,
    "企业总览按实际样例流水加总，可按项目、员工和模型筛选。用量未回传的记录单列；本段演示对话不会发起模型请求。",
  ],
  [
    /分工|负责|参与|谁/,
    "这个样例里，预约 API 任务负责传输字段，预约页面任务负责换算与呈现，业务决定由项目负责人确认。",
  ],
  [
    /测试|验收|版本|成果/,
    "核对两个值：API 的 duration 是 180 秒，页面显示 3 分钟。在固定成果评审中，可打开同一版本的预览和检查记录。",
  ],
];
function answerQuestion(text) {
  return (
    questions.find(([matches]) => matches.test(text))?.[1] ||
    "这段本地演示可以回答预约分工、时长单位、验收成果和项目用量。你也可以点「下一句」继续样例对话。"
  );
}
function Icon({ name, size = 16 }) {
  return <HarnessIcon name={name} size={size} />;
}
function Link({ to, children }) {
  return (
    <a className="bc-link" href={to} target="_top">
      {children}
      <Icon name="chevron-right" size={14} />
    </a>
  );
}
function CompanyReceipt() {
  const [totals, setTotals] = useState(null);
  const [hint, setHint] = useState("正在读取企业样例账本…");
  useEffect(() => {
    let closed = false,
      timer,
      controller;
    async function refresh() {
      clearTimeout(timer);
      controller?.abort();
      if (document.hidden) {
        setTotals(null);
        return;
      }
      const request = new AbortController();
      controller = request;
      try {
        const response = await fetch("/api/enterprise/overview", {
          cache: "no-store",
          signal: request.signal,
        });
        if (
          !response.ok ||
          response.headers.get("X-MeldLoop-Sample") !== "enterprise"
        ) {
          throw new Error(
            response.status === 403 || response.status === 401
              ? "当前身份没有企业报表权限。"
              : "企业样例账本暂不可用。",
          );
        }
        const data = await response.json();
        if (closed || request.signal.aborted) return;
        setTotals({
          projects: new Set([
            ...data.projects.map((p) => p.id),
            ...data.tasks.map((t) => t.project),
            ...data.usage.map((r) => r.project),
          ]).size,
          tasks: data.tasks.length,
          tokens: data.usage.reduce((sum, r) => sum + (r.tokens ?? 0), 0),
          unknown: data.usage.filter((r) => r.tokens == null).length,
        });
      } catch (err) {
        if (closed || request.signal.aborted) return;
        setTotals(null);
        setHint(err.message);
      } finally {
        if (!closed && !request.signal.aborted)
          timer = setTimeout(refresh, 3000);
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
  }, []);
  return (
    <div className="bc-evidence">
      {totals ? (
        <div className="bc-company">
          <small>企业样例账本 · 全公司</small>
          <div>
            <span>
              <b>{totals.projects}</b> 个项目
            </span>
            <span>
              <b>{totals.tasks}</b> 项任务
            </span>
            <span>
              <b>{totals.tokens.toLocaleString("zh-CN")}</b> Token
            </span>
          </div>
          <small>用量待回传 {totals.unknown} 条</small>
        </div>
      ) : (
        <div className="bc-ledger">{hint}</div>
      )}
      <Link to="/desktop/enterprise-sample">以企业负责人查看报表</Link>
    </div>
  );
}
function Evidence({ index, data, current }) {
  const [seconds, setSeconds] = useState(180);
  switch (index) {
    case 0:
      return (
        <div className="bc-tasks">
          <div>
            <ModelProviderIcon brand="codex" size={18} />
            <span>
              <b>预约 API</b>
              <small>明确 duration 的传输单位</small>
            </span>
          </div>
          <div>
            <ModelProviderIcon brand="claude" size={18} />
            <span>
              <b>预约页面</b>
              <small>展示预约人能看懂的时长</small>
            </span>
          </div>
        </div>
      );
    case 1:
      return (
        <div className="bc-evidence">
          <div className="bc-sources">
            <div>
              <small>预约 API · v1</small>
              <b>按秒传输</b>
            </div>
            <div>
              <small>预约页面 · v1</small>
              <b>按分钟接收</b>
            </div>
          </div>
          <Link to="/desktop/member-coordination-sample">
            以样例成员查看双方依据
          </Link>
        </div>
      );
    case 2:
      return (
        <div className="bc-evidence">
          <div className="bc-code">
            <code>duration / 60</code>
            <span>仅在页面展示时换算</span>
          </div>
          <Link to="/desktop/newcomer-sample">查看新成员简报</Link>
        </div>
      );
    case 3:
      return (
        <div className="bc-evidence">
          <div className="bc-preview">
            <label>
              API 时长
              <select
                value={seconds}
                onChange={(e) => setSeconds(Number(e.target.value))}
              >
                {[60, 180, 300, 600].map((n) => (
                  <option value={n} key={n}>
                    {n} 秒
                  </option>
                ))}
              </select>
            </label>
            <Icon name="chevron-right" />
            <div>
              <small>预约页面 · 服务时长</small>
              <strong aria-live="polite">{seconds / 60} 分钟</strong>
            </div>
          </div>
          <Link to="/desktop/fixed-sample">打开原始固定成果</Link>
        </div>
      );
    case 4:
      return <CompanyReceipt />;
    default:
      return (
        <BookingLiveEvidence index={index} data={data} current={current} />
      );
  }
}
function Speaker({ name, role }) {
  const brand =
    name === "Codex" ? "codex" : name === "Claude Code" ? "claude" : null;
  return (
    <div className="bc-speaker">
      {brand ? (
        <ModelProviderIcon brand={brand} size={19} />
      ) : (
        <HomeLogo size={20} />
      )}
      <b>{name}</b>
      <span>{role}</span>
    </div>
  );
}

export default function BookingConversation() {
  const [stage, setStage] = useState(savedStage);
  const [draft, setDraft] = useState(() => chapters[stage + 1]?.prompt || "");
  const [live, setLive] = useState(null);
  const [problem, setProblem] = useState("");
  const [working, setWorking] = useState(false);
  const busy = useRef(false);
  const freshRun = useRef(false);
  const entryStage = useRef(stage);
  const [playing, setPlaying] = useState(false);
  const [pending, setPending] = useState(null);
  const [extras, setExtras] = useState([]);
  const [typed, setTyped] = useState("");
  const scroll = useRef(null),
    composer = useRef(null),
    follow = useRef(true);
  const next = chapters[stage + 1],
    last = stage === chapters.length - 1;

  useEffect(() => {
    if (!liveDemo) return;
    let active = true;
    tourRequest()
      .then(async (data) => {
        if (!active) return;
        let position = entryStage.current;
        if (data.phase === "reopening" && data.newProcess) {
          data = await tourRequest("verify");
          if (!active) return;
          position = 11;
        } else if (position === 0 && data.verifiedThisLaunch) {
          position = 11;
        } else if (
          position === 0 &&
          data.phase !== "new" &&
          data.phase !== "verified"
        ) {
          position = data.phase === "revoked" ? 6 : phaseStage[data.phase];
        }
        position = Math.min(position, phaseStage[data.phase] ?? 4);
        freshRun.current = position < 5 && data.phase !== "new";
        setLive(data);
        setStage(position);
        if (position === 0 && autoLaunch) setPlaying(true);
        setDraft(chapters[position + 1]?.prompt || "");
      })
      .catch((e) => {
        if (active) setProblem(e.message);
      });
    return () => {
      active = false;
    };
  }, []);
  useEffect(() => {
    if (window.parent !== window)
      window.parent.postMessage(
        { type: "agentflow-chat-ready" },
        location.origin,
      );
    const media = matchMedia("(prefers-color-scheme: dark)");
    const theme = () => {
      document.documentElement.dataset.theme = resolveTheme(
        readThemePreference(localStorage),
        media.matches,
      );
    };
    const hide = () => {
      if (document.hidden && !autoLaunch) setPlaying(false);
    };
    theme();
    media.addEventListener("change", theme);
    window.addEventListener("storage", theme);
    document.addEventListener("visibilitychange", hide);
    return () => {
      media.removeEventListener("change", theme);
      window.removeEventListener("storage", theme);
      document.removeEventListener("visibilitychange", hide);
    };
  }, []);
  useEffect(() => {
    try {
      sessionStorage.setItem(stageKey, String(stage));
    } catch {
      /* Playback works without storage. */
    }
  }, [stage]);
  useEffect(() => {
    if (!playing || pending || working || last) return;
    const t = setTimeout(() => {
      follow.current = true;
      advance(stage + 1);
    }, 5200);
    return () => clearTimeout(t);
  }, [playing, pending, working, stage, next, last]);
  useEffect(() => {
    if (!pending) return;
    const chapter = chapters[pending.chapter];
    const reply = chapter?.answer || answerQuestion(pending.text);
    const reduced = matchMedia("(prefers-reduced-motion: reduce)").matches;
    let timer;
    const start = performance.now() + (reduced ? 0 : 350);
    function reveal() {
      const elapsed = Math.max(0, performance.now() - start);
      const count = reduced
        ? reply.length
        : Math.min(4 + Math.floor(elapsed / 42) * 4, reply.length);
      if (count < reply.length) {
        setTyped(reply.slice(0, count));
        timer = setTimeout(reveal, 42);
        return;
      }
      if (pending.chapter != null) {
        setStage(pending.chapter);
        setDraft(chapters[pending.chapter + 1]?.prompt || "");
        if (pending.chapter === chapters.length - 1) setPlaying(false);
      } else {
        setExtras((items) => [
          ...items,
          { stage, text: pending.text, answer: answerQuestion(pending.text) },
        ]);
        setDraft(next?.prompt || "");
      }
      setTyped("");
      setPending(null);
    }
    timer = setTimeout(reveal, reduced ? 0 : 350);
    return () => clearTimeout(timer);
  }, [pending, stage, next]);
  useLayoutEffect(() => {
    if (follow.current && scroll.current)
      scroll.current.scrollTop = scroll.current.scrollHeight;
  }, [stage, pending, typed, extras]);

  // Receipts can arrive after the reply has finished typing. Follow their
  // actual rendered height unless the presenter has scrolled back to read.
  useLayoutEffect(() => {
    const pane = scroll.current;
    const thread = pane?.querySelector(".bc-thread");
    if (!thread) return;
    const observer = new ResizeObserver(() => {
      if (follow.current) pane.scrollTop = pane.scrollHeight;
    });
    observer.observe(thread);
    observer.observe(pane);
    return () => observer.disconnect();
  }, []);

  async function advance(n) {
    if (busy.current) return;
    const chapter = chapters[n];
    setProblem("");
    if (chapter.action) {
      busy.current = true;
      setWorking(true);
      try {
        let data = await tourRequest();
        if (n === 5 && freshRun.current) {
          data = await tourRequest("reset");
          freshRun.current = false;
        }
        if (n === 7) {
          await readAudit(data.operation);
        } else if (n === 11 && data.phase !== "verified") {
          data = await tourRequest("reopen");
          if (!data.newProcess) {
            setLive(data);
            setPlaying(false);
            const a = document.createElement("a");
            a.href = "/desktop/reopen-conversation-demo";
            a.target = "_top";
            a.click();
            return;
          }
          data = await tourRequest("verify");
        } else if (
          n > phaseStage[data.phase] ||
          (n === 6 && data.phase === "handoff")
        ) {
          data = await tourRequest(chapter.action);
        }
        if (phaseStage[data.phase] < n) throw Error("请先完成前一项操作。");
        setLive(data);
      } catch (e) {
        setProblem(e.message);
        setPlaying(false);
        return;
      } finally {
        busy.current = false;
        setWorking(false);
      }
    }
    follow.current = true;
    setDraft("");
    setPending({ chapter: n, text: chapter.prompt });
  }
  function go(n) {
    if (busy.current) return;
    setPlaying(false);
    setPending(null);
    setTyped("");
    follow.current = true;
    setExtras((items) => items.filter((x) => x.stage <= n));
    setStage(n);
    setDraft(chapters[n + 1]?.prompt || "");
    requestAnimationFrame(() => {
      if (scroll.current)
        scroll.current.scrollTop = scroll.current.scrollHeight;
    });
  }
  async function restart() {
    if (busy.current) return false;
    setPlaying(false);
    setPending(null);
    setProblem("");
    if (live && live.phase !== "new") {
      busy.current = true;
      setWorking(true);
      try {
        setLive(await tourRequest("reset"));
      } catch (e) {
        setProblem(e.message);
        return false;
      } finally {
        busy.current = false;
        setWorking(false);
      }
    }
    freshRun.current = false;
    setExtras([]);
    go(0);
    return true;
  }
  function send(value) {
    const text = value.trim();
    if (!text || pending || busy.current) return;
    follow.current = true;
    setPlaying(false);
    if (text === next?.prompt) {
      advance(stage + 1);
      return;
    }
    setDraft("");
    setPending({ text });
  }
  async function play() {
    if (playing) {
      setPlaying(false);
      return;
    }
    if (last && !(await restart())) return;
    follow.current = true;
    setPlaying(true);
  }
  return (
    <div className="bc-shell">
      <aside className="bc-sidebar">
        <div className="bc-brand">
          <HomeLogo size={24} />
          <b>MeldLoop</b>
        </div>
        <p className="bc-sidebar-label">演示流程</p>
        <nav aria-label="演示流程">
          {chapters.map((c, i) => (
            <button
              key={c.title}
              aria-current={stage === i ? "step" : undefined}
              disabled={
                working ||
                (i > 4 &&
                  (freshRun.current || i > (phaseStage[live?.phase] ?? 4)))
              }
              onClick={() => go(i)}
            >
              <Icon name={c.icon} />
              <span>{c.title}</span>
              {i < stage && <Icon name="check" size={13} />}
            </button>
          ))}
        </nav>
        <a href="/#/collaboration" target="_top" className="bc-home">
          <Icon name="home-start" />
          返回工作台首页
        </a>
      </aside>
      <main className="bc-main">
        <header className="bc-head">
          <div>
            <h1>预约时长交付</h1>
            <span className="bc-kicker">预置对话演示</span>
          </div>
          <div className="bc-controls">
            <button
              aria-pressed={playing}
              onClick={play}
              disabled={working || (!!pending && !playing)}
            >
              <Icon name={playing ? "pause" : "play"} />
              {playing ? "暂停播放" : "自动播放"}
            </button>
            <button
              disabled={working}
              onClick={restart}
              aria-label="重新演示"
              title="重新演示"
            >
              <Icon name="refresh" />
            </button>
          </div>
        </header>
        <div className="bc-mobile">
          <label>
            演示进度
            <select value={stage} onChange={(e) => go(Number(e.target.value))}>
              {chapters.map((c, i) => (
                <option
                  key={i}
                  value={i}
                  disabled={
                    i > 4 &&
                    (freshRun.current || i > (phaseStage[live?.phase] ?? 4))
                  }
                >
                  {i + 1} / {chapters.length} · {c.title}
                </option>
              ))}
            </select>
          </label>
          <a href="/#/collaboration" target="_top">
            返回首页
          </a>
        </div>
        <div
          className="bc-scroll"
          ref={scroll}
          onScroll={(e) => {
            const el = e.currentTarget;
            follow.current =
              el.scrollHeight - el.scrollTop - el.clientHeight < 90;
          }}
        >
          <div className="bc-thread">
            {chapters.slice(0, stage + 1).map((c, i) => (
              <section className="bc-turn" key={c.title} aria-label={c.title}>
                <div className="bc-user">{c.prompt}</div>
                <div className="bc-answer">
                  <Speaker name={c.actor} role={c.role} />
                  <p>{c.answer}</p>
                  <div onClick={() => setPlaying(false)}>
                    <Evidence index={i} current={i === stage} data={live} />
                  </div>
                </div>
                {extras
                  .filter((q) => q.stage === i)
                  .map((q, j) => (
                    <React.Fragment key={j}>
                      <div className="bc-user">{q.text}</div>
                      <div className="bc-answer">
                        <Speaker name="MeldLoop" role="样例答复" />
                        <p>{q.answer}</p>
                      </div>
                    </React.Fragment>
                  ))}
              </section>
            ))}
            {pending && (
              <div className="bc-turn">
                <div className="bc-user">{pending.text}</div>
                {typed ? (
                  <div className="bc-answer">
                    <Speaker
                      name={chapters[pending.chapter]?.actor || "MeldLoop"}
                      role="回复中"
                    />
                    <p>
                      {typed}
                      <span className="bc-cursor" aria-hidden="true" />
                    </p>
                  </div>
                ) : (
                  <div className="bc-typing" role="status">
                    正在回复<span>…</span>
                  </div>
                )}
              </div>
            )}
          </div>
        </div>
        <footer className="bc-footer">
          <div className="bc-composer">
            {problem && (
              <div className="bc-error" role="alert">
                {problem} 可再次发送下一句。
              </div>
            )}
            <div className="bc-composer-meta">
              <span>
                <span className="bc-dot" />
                {working
                  ? "正在核对工作台记录"
                  : pending
                    ? "正在回复"
                    : playing
                      ? "自动播放中"
                      : last
                        ? "演示已完成"
                        : `下一步 · ${next.title}`}
              </span>
              {!pending && next && draft !== next.prompt && (
                <button
                  onClick={() => {
                    setPlaying(false);
                    setDraft(next.prompt);
                    composer.current?.focus();
                  }}
                >
                  下一句
                </button>
              )}
            </div>
            <form
              onSubmit={(e) => {
                e.preventDefault();
                send(draft);
              }}
            >
              <textarea
                aria-label="演示消息"
                ref={composer}
                rows={2}
                maxLength={500}
                disabled={!!pending || working}
                placeholder="可以追问分工、规则、验收或用量…"
                value={draft}
                onChange={(e) => {
                  setPlaying(false);
                  setDraft(e.target.value);
                }}
                onKeyDown={(e) => {
                  if (
                    e.key === "Enter" &&
                    !e.shiftKey &&
                    !e.nativeEvent.isComposing &&
                    e.keyCode !== 229
                  ) {
                    e.preventDefault();
                    send(draft);
                  }
                }}
              />
              <button
                type="submit"
                className={
                  "bc-send" +
                  (next?.action && draft === next.prompt ? " bc-action" : "")
                }
                aria-label={
                  next?.action && draft === next.prompt
                    ? next.title
                    : "发送演示消息"
                }
                disabled={working || !!pending || !draft.trim()}
              >
                {next?.action && draft === next.prompt ? (
                  next.title
                ) : (
                  <Icon name="arrow-up" size={19} />
                )}
              </button>
            </form>
          </div>
          <div className="bc-note">
            本地情景回放 · 可编辑消息或自动播放 · 无模型调用
          </div>
        </footer>
      </main>
    </div>
  );
}
