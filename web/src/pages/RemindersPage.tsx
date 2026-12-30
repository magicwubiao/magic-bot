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

  const load = useCallback(async () => {
    try {
      const data = await api<{ reminders?: Reminder[] }>("/api/reminders");
      setList(data.reminders || []);
    } catch (e) {
      toast("加载失败：" + errMsg(e), true);
    } finally {
      setLoading(false);
    }
  }, [toast]);

  useEffect(() => {
    void load();
  }, [load]);

  async function create() {
    if (!text.trim() || !when.trim()) {
      toast("请填写提醒内容和时间", true);
      return;
    }
    setBusy(true);
    try {
      await api("/api/reminders", {
        method: "POST",
        body: { text: text.trim(), when: when.trim(), bot: bot || undefined },
      });
      toast("已创建提醒");
      setText("");
      setWhen("");
      await load();
    } catch (e) {
      toast("创建失败：" + errMsg(e), true);
    } finally {
      setBusy(false);
    }
  }

  async function remove(id: string) {
    if (
      !(await confirmDialog({
        title: "取消提醒",
        message: "确定取消该提醒？",
        confirmText: "取消提醒",
        cancelText: "保留",
        danger: true,
      }))
    )
      return;
    try {
      await api("/api/reminders/" + encodeURIComponent(id), { method: "DELETE" });
      toast("已取消");
      await load();
    } catch (e) {
      toast("取消失败：" + errMsg(e), true);
    }
  }

  return (
    <>
      <div className="panel">
        <div className="panel-head">
          <h2>新建提醒</h2>
        </div>
        <div className="panel-sub">
          到点后会在右上角通知中心（站内推送）提醒你，同时可通过对话中的 remind 工具由模型自动创建。
          时间支持 <span className="mono">10m</span>、<span className="mono">2h</span>、
          <span className="mono">15:30</span>、<span className="mono">2026-12-31 09:00</span> 或 RFC3339。
        </div>
        <div className="inline-form">
          <div className="field">
            <label>提醒内容</label>
            <input
              value={text}
              onChange={(e) => setText(e.target.value)}
              maxLength={500}
              placeholder="如：下午三点开会"
            />
          </div>
          <div className="field">
            <label>时间</label>
            <input
              value={when}
              onChange={(e) => setWhen(e.target.value)}
              placeholder="10m / 15:30 / 2026-12-31 09:00"
            />
          </div>
          <div className="field">
            <label>机器人（可选）</label>
            <select value={bot} onChange={(e) => setBot(e.target.value)}>
              <option value="">默认</option>
              {bots.map((b) => (
                <option key={b.name} value={b.name}>
                  {b.name}
                </option>
              ))}
            </select>
          </div>
          <button type="button" className="btn" disabled={busy} onClick={() => void create()}>
            {busy ? "创建中…" : "创建提醒"}
          </button>
        </div>
      </div>

      <div className="panel">
        <div className="panel-head">
          <h2>待触发提醒</h2>
          <button type="button" className="btn ghost sm" onClick={() => void load()}>
            刷新
          </button>
        </div>
        {loading ? (
          <div className="loading">加载中…</div>
        ) : list.length ? (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>触发时间</th>
                  <th>内容</th>
                  <th>机器人</th>
                  <th>来源</th>
                  <th>操作</th>
                </tr>
              </thead>
              <tbody>
                {list.map((r) => (
                  <tr key={r.id}>
                    <td>{new Date(r.due_at).toLocaleString()}</td>
                    <td>{r.text}</td>
                    <td>{r.bot || "-"}</td>
                    <td>{r.platform}</td>
                    <td>
                      <button type="button" className="btn ghost sm" onClick={() => void remove(r.id)}>
                        取消
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <div className="empty">暂无待触发提醒</div>
        )}
      </div>
    </>
  );
}
