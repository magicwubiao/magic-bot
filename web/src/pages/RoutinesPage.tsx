import { t as tr } from "../i18n";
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
  const [creating, setCreating] = useState(false);
  const [acting, setActing] = useState("");
  const [editingId, setEditingId] = useState<string | null>(null);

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
      toast(tr("加载失败：{error}", { error: errMsg(e) }), true);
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
        if (alive) toast(tr("无法加载运行记录：{error}", { error: errMsg(e) }), true);
      });
    return () => {
      alive = false;
    };
  }, [runsFor, toast]);

  function resetForm() {
    setEditingId(null);
    setName("");
    setCron("");
    setEvent("");
    setPlatform("");
    setChannelID("");
    setDryRun(false);
    setPrompt("");
  }

  function startEdit(rt: Routine) {
    setEditingId(rt.id);
    setName(rt.name || "");
    setBot(rt.bot || bot);
    setCron(rt.cron || "");
    setEvent(rt.event || "");
    setPlatform(rt.platform || "");
    setChannelID(rt.channel_id || "");
    setDryRun(!!rt.dry_run);
    setPrompt(rt.prompt || "");
    window.scrollTo({ top: 0, behavior: "smooth" });
  }

  async function create() {
    if (creating) return;
    setCreating(true);
    try {
      if (editingId !== null) {
        await api("/api/routines/" + encodeURIComponent(editingId), {
          method: "PATCH",
          body: {
            name: name.trim(),
            cron: cron.trim(),
            event: event.trim(),
            platform: platform.trim(),
            channel_id: channelID.trim(),
            dry_run: dryRun,
            prompt,
          },
        });
        toast(tr("已更新"));
      } else {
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
        toast(tr("已创建"));
      }
      resetForm();
      await load();
    } catch (e) {
      toast(
        editingId !== null
          ? tr("更新失败：{error}", { error: errMsg(e) })
          : tr("创建失败：{error}", { error: errMsg(e) }),
        true,
      );
    } finally {
      setCreating(false);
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
      toast(tr("运行完成：{status}", { status: (r && r.status) || "ok" }));
      setRunsFor(rt.id);
      await load();
    } catch (e) {
      toast(tr("运行失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setRunningId("");
    }
  }

  async function toggle(rt: Routine) {
    if (acting) return;
    const action = rt.enabled ? "pause" : "resume";
    setActing("t" + rt.id);
    try {
      await api("/api/routines/" + encodeURIComponent(rt.id) + "/" + action, {
        method: "POST",
        body: {},
      });
      toast(action === "pause" ? tr("已暂停") : tr("已恢复"));
      await load();
    } catch (e) {
      toast(tr("操作失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setActing("");
    }
  }

  async function remove(rt: Routine) {
    if (acting) return;
    if (
      !(await confirmDialog({
        title: tr("删除例行任务"),
        message: tr("删除这个例行任务？"),
        confirmText: tr("删除"),
        danger: true,
      }))
    )
      return;
    setActing("d" + rt.id);
    try {
      await api("/api/routines/" + encodeURIComponent(rt.id), { method: "DELETE" });
      toast(tr("已删除"));
      if (runsFor === rt.id) setRunsFor("");
      if (editingId === rt.id) resetForm();
      await load();
    } catch (e) {
      toast(tr("删除失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setActing("");
    }
  }

  return (
    <>
      <div className="panel">
        <div className="panel-head">
          <h2>{editingId !== null ? tr("编辑例行任务") : tr("例行任务（Routines）")}</h2>
          <span className="muted">{tr("{n} 个", { n: fmtNum(list.length) })}</span>
        </div>
        <p className="panel-sub">
          {tr("按 cron 定时或外部事件（POST /api/events/<name>）触发机器人执行 prompt，并可把结果发送回指定渠道。prompt 可用 {{event}} 与 {{payload}} 占位符。")}
        </p>
        <form
          className="inline-form"
          onSubmit={(e) => {
            e.preventDefault();
            void create();
          }}
        >
          <div className="field small">
            <label>{tr("名称")}</label>
            <input value={name} onChange={(e) => setName(e.target.value)} placeholder={tr("每日简报")} />
          </div>
          <div className="field small">
            <label>{tr("机器人")}</label>
            <select value={bot} disabled={editingId !== null} onChange={(e) => setBot(e.target.value)}>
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
            <label>{tr("事件（可选）")}</label>
            <input value={event} onChange={(e) => setEvent(e.target.value)} placeholder="github.push" />
          </div>
          <div className="field small">
            <label>{tr("投递平台（可选）")}</label>
            <input
              value={platform}
              onChange={(e) => setPlatform(e.target.value)}
              placeholder="telegram / slack…"
            />
          </div>
          <div className="field small">
            <label>{tr("频道 / 会话 ID")}</label>
            <input
              value={channelID}
              onChange={(e) => setChannelID(e.target.value)}
              placeholder={tr("投递目标")}
            />
          </div>
          <label className="check-label">
            <input type="checkbox" checked={dryRun} onChange={(e) => setDryRun(e.target.checked)} />
            {tr("仅试运行（不投递）")}</label>
          <div className="field" style={{ flexBasis: "100%" }}>
            <label>Prompt</label>
            <textarea
              value={prompt}
              onChange={(e) => setPrompt(e.target.value)}
              placeholder={tr("总结 {{event}}：{{payload}}")}
            />
          </div>
          <button type="submit" className="btn" disabled={creating}>
            {creating
              ? tr("保存中…")
              : editingId !== null
                ? tr("保存修改")
                : tr("创建例行任务")}
          </button>
          {editingId !== null ? (
            <button type="button" className="btn ghost" disabled={creating} onClick={resetForm}>
              {tr("取消编辑")}
            </button>
          ) : null}
        </form>
        {loading ? (
          <div className="loading">{tr("加载中…")}</div>
        ) : list.length ? (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>{tr("名称")}</th>
                  <th>{tr("机器人")}</th>
                  <th>{tr("触发")}</th>
                  <th>{tr("投递")}</th>
                  <th>{tr("下次运行")}</th>
                  <th>{tr("状态")}</th>
                  <th>{tr("操作")}</th>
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
                          {r.enabled ? tr("运行中") : tr("已暂停")}
                        </span>
                      </td>
                      <td className="nowrap">
                        <button
                          type="button"
                          className="btn sm"
                          disabled={runningId === r.id}
                          onClick={() => void runNow(r)}
                        >
                          {runningId === r.id ? tr("运行中…") : tr("立即运行")}
                        </button>{" "}
                        <button
                          type="button"
                          className="btn ghost sm"
                          disabled={!!acting}
                          onClick={() => startEdit(r)}
                        >
                          {tr("编辑")}
                        </button>{" "}
                        <button
                          type="button"
                          className="btn ghost sm"
                          onClick={() => setRunsFor(runsFor === r.id ? "" : r.id)}
                        >
                          {runsFor === r.id ? tr("收起记录") : tr("运行记录")}
                        </button>{" "}
                        <button
                          type="button"
                          className="btn ghost sm"
                          disabled={acting === "t" + r.id}
                          onClick={() => void toggle(r)}
                        >
                          {acting === "t" + r.id ? tr("处理中…") : r.enabled ? tr("暂停") : tr("恢复")}
                        </button>{" "}
                        <button
                          type="button"
                          className="btn danger sm"
                          disabled={acting === "d" + r.id}
                          onClick={() => void remove(r)}
                        >
                          {acting === "d" + r.id ? tr("处理中…") : tr("删除")}</button>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        ) : (
          <div className="empty">{tr("暂无例行任务")}</div>
        )}
      </div>

      {runsFor ? (
        <div className="panel">
          <div className="panel-head">
            <h2>{tr("运行记录")}</h2>
            <span className="mono muted">{runsFor}</span>
          </div>
          {runs.length ? (
            <div className="table-wrap">
              <table>
                <thead>
                  <tr>
                    <th>{tr("时间")}</th>
                    <th>{tr("触发")}</th>
                    <th>{tr("状态")}</th>
                    <th>{tr("耗时")}</th>
                    <th>{tr("输出")}</th>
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
            <div className="empty">{tr("暂无运行记录")}</div>
          )}
        </div>
      ) : null}
    </>
  );
}
