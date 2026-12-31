import { t as tr } from "../i18n";
import { useCallback, useEffect, useState } from "react";
import { api, errMsg } from "../api";
import { useApp } from "../context";
import { confirmDialog } from "../components/Dialog";

interface Reminder {
  id: string;
  bot?: string;
  platform: string;
  channel_id: string;
  text: string;
  due_at: string;
  created_at?: string;
}

export function RemindersPage() {
  const { toast, bots } = useApp();
  const [list, setList] = useState<Reminder[]>([]);
  const [loading, setLoading] = useState(true);
  const [text, setText] = useState("");
  const [when, setWhen] = useState("");
  const [bot, setBot] = useState("");
  const [busy, setBusy] = useState(false);
  const [removing, setRemoving] = useState("");
  const [editingId, setEditingId] = useState<string | null>(null);

  function toLocalInput(iso?: string): string {
    if (!iso) return "";
    const d = new Date(iso);
    if (isNaN(d.getTime())) return "";
    const pad = (n: number) => String(n).padStart(2, "0");
    return (
      d.getFullYear() +
      "-" +
      pad(d.getMonth() + 1) +
      "-" +
      pad(d.getDate()) +
      "T" +
      pad(d.getHours()) +
      ":" +
      pad(d.getMinutes())
    );
  }

  function resetForm() {
    setEditingId(null);
    setText("");
    setWhen("");
    setBot("");
  }

  function startEdit(r: Reminder) {
    setEditingId(r.id);
    setText(r.text);
    setWhen(toLocalInput(r.due_at));
    setBot(r.bot || "");
    window.scrollTo({ top: 0, behavior: "smooth" });
  }

  const load = useCallback(async () => {
    try {
      const data = await api<{ reminders?: Reminder[] }>("/api/reminders");
      setList(data.reminders || []);
    } catch (e) {
      toast(tr("加载失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setLoading(false);
    }
  }, [toast]);

  useEffect(() => {
    void load();
  }, [load]);

  async function create() {
    if (busy) return;
    if (!text.trim() || !when.trim()) {
      toast(tr("请填写提醒内容和时间"), true);
      return;
    }
    setBusy(true);
    try {
      if (editingId !== null) {
        await api("/api/reminders/" + encodeURIComponent(editingId), {
          method: "PATCH",
          body: { text: text.trim(), when: when.trim() },
        });
        toast(tr("提醒已更新"));
      } else {
        await api("/api/reminders", {
          method: "POST",
          body: { text: text.trim(), when: when.trim(), bot: bot || undefined },
        });
        toast(tr("已创建提醒"));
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
      setBusy(false);
    }
  }

  async function remove(id: string) {
    if (
      !(await confirmDialog({
        title: tr("取消提醒"),
        message: tr("确定取消该提醒？"),
        confirmText: tr("取消提醒"),
        cancelText: tr("保留"),
        danger: true,
      }))
    )
      return;
    setRemoving(id);
    try {
      await api("/api/reminders/" + encodeURIComponent(id), { method: "DELETE" });
      toast(tr("已取消"));
      if (editingId === id) resetForm();
      await load();
    } catch (e) {
      toast(tr("取消失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setRemoving("");
    }
  }

  return (
    <>
      <div className="panel">
        <div className="panel-head">
          <h2>{editingId !== null ? tr("编辑提醒") : tr("新建提醒")}</h2>
        </div>
        <div className="panel-sub">
          {tr("到点后会在右上角通知中心（站内推送）提醒你，同时可通过对话中的 remind 工具由模型自动创建。")}{" "}
          {tr("时间支持")} <span className="mono">10m</span>{tr("、")}<span className="mono">2h</span>{tr("、")}
          <span className="mono">15:30</span>{tr("、")}<span className="mono">2026-12-31 09:00</span> {tr("或 RFC3339。")}</div>
        <form
          className="inline-form"
          onSubmit={(e) => {
            e.preventDefault();
            void create();
          }}
        >
          <div className="field">
            <label>{tr("提醒内容")}</label>
            <input
              value={text}
              onChange={(e) => setText(e.target.value)}
              maxLength={500}
              placeholder={tr("如：下午三点开会")}
            />
          </div>
          <div className="field">
            <label>{tr("时间")}</label>
            <input
              value={when}
              onChange={(e) => setWhen(e.target.value)}
              placeholder="10m / 15:30 / 2026-12-31 09:00"
            />
          </div>
          <div className="field">
            <label>{tr("机器人（可选）")}</label>
            <select value={bot} disabled={editingId !== null} onChange={(e) => setBot(e.target.value)}>
              <option value="">{tr("默认")}</option>
              {bots.map((b) => (
                <option key={b.name} value={b.name}>
                  {b.name}
                </option>
              ))}
            </select>
          </div>
          <button type="submit" className="btn" disabled={busy}>
            {busy ? tr("保存中…") : editingId !== null ? tr("保存修改") : tr("创建提醒")}
          </button>
          {editingId !== null ? (
            <button type="button" className="btn ghost" disabled={busy} onClick={resetForm}>
              {tr("取消编辑")}
            </button>
          ) : null}
        </form>
      </div>

      <div className="panel">
        <div className="panel-head">
          <h2>{tr("待触发提醒")}</h2>
          <button type="button" className="btn ghost sm" onClick={() => void load()}>
            {tr("刷新")}</button>
        </div>
        {loading ? (
          <div className="loading">{tr("加载中…")}</div>
        ) : list.length ? (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>{tr("触发时间")}</th>
                  <th>{tr("内容")}</th>
                  <th>{tr("机器人")}</th>
                  <th>{tr("来源")}</th>
                  <th>{tr("操作")}</th>
                </tr>
              </thead>
              <tbody>
                {list.map((r) => (
                  <tr key={r.id}>
                    <td>{new Date(r.due_at).toLocaleString()}</td>
                    <td>{r.text}</td>
                    <td>{r.bot || "-"}</td>
                    <td>{r.platform}</td>
                    <td className="nowrap">
                      <button
                        type="button"
                        className="btn ghost sm"
                        disabled={!!removing}
                        onClick={() => startEdit(r)}
                      >
                        {tr("编辑")}</button>{" "}
                      <button
                        type="button"
                        className="btn ghost sm"
                        disabled={removing === r.id}
                        onClick={() => void remove(r.id)}
                      >
                        {removing === r.id ? tr("处理中…") : tr("取消")}</button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <div className="empty">{tr("暂无待触发提醒")}</div>
        )}
      </div>
    </>
  );
}
