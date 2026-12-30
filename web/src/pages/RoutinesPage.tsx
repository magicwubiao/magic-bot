import { useCallback, useEffect, useState } from "react";
import { api, errMsg } from "../api";
import { useApp } from "../context";
import { fmtNum, fmtTime } from "../utils";
import { confirmDialog } from "../components/Dialog";

interface Routine {
  id: string;
  name: string;
  bot?: string;
  prompt?: string;
  cron?: string;
  event?: string;
  platform?: string;
  channel_id?: string;
  dry_run?: boolean;
  enabled: boolean;
  next_run_at?: string;
}

interface Run {
  id?: string;
  started_at?: string;
  triggered_by?: string;
  status: string;
  duration_ms?: number;
  output?: string;
  error?: string;
}

export function RoutinesPage() {
  const { bots, loadBots, toast } = useApp();
  const [list, setList] = useState<Routine[]>([]);
  const [runsFor, setRunsFor] = useState("");
  const [runs, setRuns] = useState<Run[]>([]);
  const [loading, setLoading] = useState(true);
  const [runningId, setRunningId] = useState("");

  const [name, setName] = useState("");
  const [bot, setBot] = useState("");
  const [cron, setCron] = useState("");
  const [event, setEvent] = useState("");
  const [platform, setPlatform] = useState("");
  const [channelID, setChannelID] = useState("");
  const [dryRun, setDryRun] = useState(false);
  const [prompt, setPrompt] = useState("");

  const load = useCallback(async () => {
    try {
      const data = await api<{ routines?: Routine[] }>("/api/routines");
      setList(data.routines || []);
    } catch (e) {
      toast("加载失败：" + errMsg(e), true);
    } finally {
      setLoading(false);
    }
  }, [toast]);

  useEffect(() => {
    void loadBots();
    void load();
  }, [loadBots, load]);

  useEffect(() => {
    if (!bot && bots.length) setBot(bots[0].name);
  }, [bots, bot]);

  useEffect(() => {
    if (!runsFor) {
      setRuns([]);
      return;
    }
    let alive = true;
    api<{ runs?: Run[] }>("/api/routines/" + encodeURIComponent(runsFor) + "/runs?limit=20")
      .then((d) => {
        if (alive) setRuns(d.runs || []);
      })
      .catch((e) => {
        if (alive) toast("无法加载运行记录：" + errMsg(e), true);
      });
    return () => {
      alive = false;
    };
  }, [runsFor, toast]);

  async function create() {
    try {
      await api("/api/routines", {
        method: "POST",
        body: {
          name: name.trim(),
          bot,
          cron: cron.trim(),
          event: event.trim(),
          platform: platform.trim(),
          channel_id: channelID.trim(),
          dry_run: dryRun,
          prompt,
        },
      });
      toast("已创建");
      setName("");
      setCron("");
      setEvent("");
      setPlatform("");
      setChannelID("");
      setDryRun(false);
      setPrompt("");
      await load();
    } catch (e) {
      toast("创建失败：" + errMsg(e), true);
    }
  }

  async function runNow(rt: Routine) {
    setRunningId(rt.id);
    try {
      const d = await api<{ run?: Run }>("/api/routines/" + encodeURIComponent(rt.id) + "/run", {
        method: "POST",
        body: {},
      });
      const r = d && d.run;
      toast("运行完成：" + ((r && r.status) || "ok"));
      setRunsFor(rt.id);
      await load();
    } catch (e) {
      toast("运行失败：" + errMsg(e), true);
    } finally {
      setRunningId("");
    }
  }

  async function toggle(rt: Routine) {
    const action = rt.enabled ? "pause" : "resume";
    try {
      await api("/api/routines/" + encodeURIComponent(rt.id) + "/" + action, {
        method: "POST",
        body: {},
      });
      toast(action === "pause" ? "已暂停" : "已恢复");
      await load();
    } catch (e) {
      toast("操作失败：" + errMsg(e), true);
    }
  }

  async function remove(rt: Routine) {
    if (
      !(await confirmDialog({
        title: "删除例行任务",
        message: "删除这个例行任务？",
        confirmText: "删除",
        danger: true,
      }))
    )
      return;
    try {
      await api("/api/routines/" + encodeURIComponent(rt.id), { method: "DELETE" });
      toast("已删除");
      if (runsFor === rt.id) setRunsFor("");
      await load();
    } catch (e) {
      toast("删除失败：" + errMsg(e), true);
    }
  }

  return (
    <>
      <div className="panel">
        <div className="panel-head">
          <h2>例行任务（Routines）</h2>
          <span className="muted">{fmtNum(list.length)} 个</span>
        </div>
        <p className="panel-sub">
          按 cron 定时或外部事件（POST /api/events/&lt;name&gt;）触发机器人执行 prompt，并可把结果发送回指定渠道。prompt
          可用 {"{{event}}"} 与 {"{{payload}}"} 占位符。
        </p>
        <div className="inline-form">
          <div className="field small">
            <label>名称</label>
            <input value={name} onChange={(e) => setName(e.target.value)} placeholder="每日简报" />
          </div>
          <div className="field small">
            <label>机器人</label>
            <select value={bot} onChange={(e) => setBot(e.target.value)}>
              {bots.map((b) => (
                <option key={b.name} value={b.name}>
                  {b.name}
                </option>
              ))}
            </select>
          </div>
          <div className="field small">
            <label>Cron</label>
            <input value={cron} onChange={(e) => setCron(e.target.value)} placeholder="0 9 * * 1-5" />
          </div>
          <div className="field small">
            <label>事件（可选）</label>
            <input value={event} onChange={(e) => setEvent(e.target.value)} placeholder="github.push" />
          </div>
          <div className="field small">
            <label>投递平台（可选）</label>
            <input
              value={platform}
              onChange={(e) => setPlatform(e.target.value)}
              placeholder="telegram / slack…"
            />
          </div>
          <div className="field small">
            <label>频道 / 会话 ID</label>
            <input
              value={channelID}
              onChange={(e) => setChannelID(e.target.value)}
              placeholder="投递目标"
            />
          </div>
          <label className="check-label">
            <input type="checkbox" checked={dryRun} onChange={(e) => setDryRun(e.target.checked)} />
            仅试运行（不投递）
          </label>
          <div className="field" style={{ flexBasis: "100%" }}>
            <label>Prompt</label>
            <textarea
              value={prompt}
              onChange={(e) => setPrompt(e.target.value)}
              placeholder="总结 {{event}}：{{payload}}"
            />
          </div>
          <button type="button" className="btn" onClick={() => void create()}>
            创建例行任务
          </button>
        </div>
        {loading ? (
          <div className="loading">加载中…</div>
        ) : list.length ? (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>名称</th>
                  <th>机器人</th>
                  <th>触发</th>
                  <th>投递</th>
                  <th>下次运行</th>
                  <th>状态</th>
                  <th>操作</th>
                </tr>
              </thead>
              <tbody>
                {list.map((r) => {
                  const trig =
                    (r.cron ? "cron " + r.cron : "") +
                    (r.event ? (r.cron ? " + " : "") + "event " + r.event : "");
                  const deliver = r.platform ? r.platform + (r.channel_id ? ":" + r.channel_id : "") : "";
                  return (
                    <tr key={r.id}>
                      <td>
                        <strong>{r.name}</strong>
                        {r.dry_run ? <span className="badge" style={{ marginLeft: 4 }}>dry-run</span> : null}
                      </td>
                      <td>{r.bot || "—"}</td>
                      <td className="mono">{trig || "—"}</td>
                      <td className="mono">{deliver || "—"}</td>
                      <td className="nowrap">{r.next_run_at ? fmtTime(r.next_run_at) : "—"}</td>
                      <td>
                        <span className={"badge " + (r.enabled ? "ok" : "")}>
                          {r.enabled ? "运行中" : "已暂停"}
                        </span>
                      </td>
                      <td className="nowrap">
                        <button
                          type="button"
                          className="btn sm"
                          disabled={runningId === r.id}
                          onClick={() => void runNow(r)}
                        >
                          {runningId === r.id ? "运行中…" : "立即运行"}
                        </button>{" "}
                        <button
                          type="button"
                          className="btn ghost sm"
                          onClick={() => setRunsFor(runsFor === r.id ? "" : r.id)}
                        >
                          {runsFor === r.id ? "收起记录" : "运行记录"}
                        </button>{" "}
                        <button
                          type="button"
                          className="btn ghost sm"
                          onClick={() => void toggle(r)}
                        >
                          {r.enabled ? "暂停" : "恢复"}
                        </button>{" "}
                        <button
                          type="button"
                          className="btn danger sm"
                          onClick={() => void remove(r)}
                        >
                          删除
                        </button>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        ) : (
          <div className="empty">暂无例行任务</div>
        )}
      </div>

      {runsFor ? (
        <div className="panel">
          <div className="panel-head">
            <h2>运行记录</h2>
            <span className="mono muted">{runsFor}</span>
          </div>
          {runs.length ? (
            <div className="table-wrap">
              <table>
                <thead>
                  <tr>
                    <th>时间</th>
                    <th>触发</th>
                    <th>状态</th>
                    <th>耗时</th>
                    <th>输出</th>
                  </tr>
                </thead>
                <tbody>
                  {runs.map((x, i) => {
                    const badge =
                      x.status === "ok" ? "ok" : x.status === "error" ? "danger" : "warn";
                    return (
                      <tr key={x.id || i}>
                        <td className="nowrap">{fmtTime(x.started_at)}</td>
                        <td>{x.triggered_by || ""}</td>
                        <td>
                          <span className={"badge " + badge}>{x.status}</span>
                        </td>
                        <td>{fmtNum(x.duration_ms)} ms</td>
                        <td>
                          <div className="mono" style={{ whiteSpace: "pre-wrap" }}>
                            {x.error || x.output || ""}
                          </div>
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          ) : (
            <div className="empty">暂无运行记录</div>
          )}
        </div>
      ) : null}
    </>
  );
}
