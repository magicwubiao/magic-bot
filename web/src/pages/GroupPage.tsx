import { t as tr } from "../i18n";
import { useCallback, useEffect, useRef, useState } from "react";
import { api, errMsg } from "../api";
import { useApp } from "../context";
import { fmtTime } from "../utils";
import { Markdown } from "../components/Markdown";
import { confirmDialog } from "../components/Dialog";
import { Send, Square, Trash2 } from "lucide-react";

interface GroupMsg {
  role: "user" | "assistant";
  content: string;
  time?: string;
  streaming?: boolean;
  error?: string;
  aborted?: boolean;
}

export function GroupPage() {
  const { bots, loadBots, toast } = useApp();
  const [selected, setSelected] = useState<string[]>([]);
  const [groupId, setGroupId] = useState("default");
  const [activeGroup, setActiveGroup] = useState("default");
  const [message, setMessage] = useState("");
  const [messages, setMessages] = useState<GroupMsg[]>([]);
  const [loading, setLoading] = useState(false);
  const [busy, setBusy] = useState(false);
  const abortRef = useRef<AbortController | null>(null);
  const endRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    void loadBots();
  }, [loadBots]);

  useEffect(() => {
    if (!selected.length && bots.length) setSelected(bots.map((b) => b.name));
    // Only initialise once when bots arrive; keep user's manual choices afterwards.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [bots.length]);

  // Debounce edits to the group id so typing does not fire a request per key.
  useEffect(() => {
    const timer = window.setTimeout(() => setActiveGroup(groupId.trim() || "default"), 350);
    return () => window.clearTimeout(timer);
  }, [groupId]);

  const loadHistory = useCallback(
    async (gid: string) => {
      setLoading(true);
      try {
        const data = await api<{
          messages?: Array<{ role: string; content: string; time?: string }>;
        }>("/api/group/" + encodeURIComponent(gid));
        setMessages(
          (data.messages || []).map((m) => ({
            role: m.role === "user" ? "user" : "assistant",
            content: m.content,
            time: m.time,
          })),
        );
      } catch (e) {
        toast(tr("加载群聊记录失败：{error}", { error: errMsg(e) }), true);
        setMessages([]);
      } finally {
        setLoading(false);
      }
    },
    [toast],
  );

  useEffect(() => {
    if (!activeGroup) return;
    void loadHistory(activeGroup);
  }, [activeGroup, loadHistory]);

  useEffect(() => {
    endRef.current?.scrollIntoView({ block: "end" });
  }, [messages]);

  useEffect(() => {
    return () => {
      abortRef.current?.abort();
    };
  }, []);

  function toggle(name: string) {
    setSelected((prev) => (prev.includes(name) ? prev.filter((n) => n !== name) : [...prev, name]));
  }

  async function send() {
    const msg = message.trim();
    if (!msg) {
      toast(tr("请输入消息"), true);
      return;
    }
    if (!selected.length) {
      toast(tr("至少选择一个机器人"), true);
      return;
    }
    if (busy) return;
    const gid = groupId.trim() || "default";
    const controller = new AbortController();
    abortRef.current = controller;
    setBusy(true);
    setMessage("");
    setMessages((prev) => [
      ...prev,
      { role: "user", content: msg, time: new Date().toISOString() },
      { role: "assistant", content: "", streaming: true },
    ]);

    const updateLast = (fn: (m: GroupMsg) => GroupMsg) => {
      setMessages((prev) => {
        const idx = prev.length - 1;
        if (idx < 0 || prev[idx].role !== "assistant") return prev;
        const next = prev.slice();
        next[idx] = fn(next[idx]);
        return next;
      });
    };

    try {
      const res = await fetch("/api/group/chat/stream", {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        signal: controller.signal,
        body: JSON.stringify({ group_id: gid, bots: selected, message: msg }),
      });
      if (!res.ok) {
        const raw = await res.text();
        let m = tr("请求失败（HTTP {status}）", { status: res.status });
        try {
          const ej = JSON.parse(raw);
          if (ej && ej.error) m = typeof ej.error === "string" ? ej.error : ej.error.message || m;
        } catch {
          /* keep default */
        }
        throw new Error(m);
      }
      const reader = res.body?.getReader();
      if (!reader) throw new Error(tr("浏览器不支持流式响应"));
      const decoder = new TextDecoder("utf-8");
      let buffer = "";
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        buffer += decoder.decode(value, { stream: true });
        let idx: number;
        while ((idx = buffer.indexOf("\n\n")) >= 0) {
          const block = buffer.slice(0, idx);
          buffer = buffer.slice(idx + 2);
          for (const line of block.split("\n")) {
            if (!line.startsWith("data: ")) continue;
            const payload = line.slice(6);
            if (!payload || payload === "[DONE]") continue;
            let obj: any;
            try {
              obj = JSON.parse(payload);
            } catch {
              continue;
            }
            if (obj.delta) {
              updateLast((m) => ({ ...m, content: m.content + obj.delta }));
            } else if (obj.error) {
              updateLast((m) => ({ ...m, error: String(obj.error) }));
            } else if (obj.done && typeof obj.reply === "string") {
              updateLast((m) => ({ ...m, content: obj.reply, streaming: false }));
            }
          }
        }
      }
      updateLast((m) =>
        m.content || m.error ? { ...m, streaming: false } : { ...m, content: tr("（空回复）"), streaming: false },
      );
    } catch (e) {
      if (controller.signal.aborted) {
        updateLast((m) => ({ ...m, aborted: true, streaming: false }));
      } else {
        const msgText = errMsg(e);
        updateLast((m) => ({ ...m, error: msgText, streaming: false }));
        toast(tr("发送失败：{error}", { error: msgText }), true);
      }
    } finally {
      if (abortRef.current === controller) abortRef.current = null;
      setBusy(false);
    }
  }

  function stop() {
    abortRef.current?.abort();
  }

  async function clearHistory() {
    if (busy) return;
    const ok = await confirmDialog({
      title: tr("清空群聊记录"),
      message: tr("清空群组「{id}」的全部群聊历史？此操作不可恢复。", { id: activeGroup }),
      confirmText: tr("清空"),
      danger: true,
    });
    if (!ok) return;
    try {
      await api("/api/group/" + encodeURIComponent(activeGroup), { method: "DELETE" });
      toast(tr("群聊记录已清空"));
      setMessages([]);
    } catch (e) {
      toast(tr("清空失败：{error}", { error: errMsg(e) }), true);
    }
  }

  return (
    <div className="panel group-chat">
      <div className="panel-head">
        <h2>{tr("多 Bot 群聊")}</h2>
        <button
          type="button"
          className="btn ghost sm"
          disabled={busy || loading || messages.length === 0}
          onClick={() => void clearHistory()}
        >
          <Trash2 size={13} aria-hidden="true" /> {tr("清空群聊记录")}
        </button>
      </div>
      <p className="panel-sub">
        {tr("每个机器人依次看到用户消息与前面机器人已给出的回复（最多 8 个机器人）；单个机器人回复时也可通过 ask_bot 工具向其他机器人咨询。同一群组 ID 共享历史，不同账号之间互相隔离。")}</p>
      <div className="group-config">
        <div className="field">
          <label htmlFor="grpId">{tr("群组 ID（同一 ID 共享会话上下文）")}</label>
          <input id="grpId" value={groupId} onChange={(e) => setGroupId(e.target.value)} />
        </div>
        <div className="field">
          <label>{tr("参与的机器人")}</label>
          <div>
            {bots.length ? (
              bots.map((b) => (
                <label key={b.name} className="check-label" style={{ marginRight: 14 }}>
                  <input
                    type="checkbox"
                    checked={selected.includes(b.name)}
                    onChange={() => toggle(b.name)}
                  />
                  {b.name}
                </label>
              ))
            ) : (
              <span className="muted">{tr("未配置机器人")}</span>
            )}
          </div>
        </div>
      </div>

      <div className="group-msgs">
        {loading ? (
          <div className="loading">{tr("加载中…")}</div>
        ) : messages.length === 0 ? (
          <div className="empty">{tr("还没有群聊消息，选择机器人后发送第一条消息吧")}</div>
        ) : (
          messages.map((m, i) => (
            <div key={i} className={"group-msg " + m.role}>
              <div className="group-msg-meta">
                <span>{m.role === "user" ? tr("我") : tr("机器人")}</span>
                {m.time ? <span className="muted">{fmtTime(m.time)}</span> : null}
              </div>
              <div className="group-msg-body">
                {m.role === "assistant" ? (
                  m.content ? (
                    <Markdown text={m.content} />
                  ) : m.streaming ? (
                    <span className="muted">{tr("正在生成…")}</span>
                  ) : null
                ) : (
                  <div style={{ whiteSpace: "pre-wrap" }}>{m.content}</div>
                )}
                {m.error ? <div className="msg-error">{m.error}</div> : null}
                {m.aborted ? <div className="msg-note">{tr("已停止生成")}</div> : null}
              </div>
            </div>
          ))
        )}
        <div ref={endRef} />
      </div>

      <div className="group-composer">
        <textarea
          id="grpMsg"
          rows={2}
          placeholder={tr("向多个机器人提问…")}
          value={message}
          disabled={busy}
          onChange={(e) => setMessage(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter" && !e.shiftKey) {
              e.preventDefault();
              void send();
            }
          }}
        />
        {busy ? (
          <button type="button" className="btn danger" onClick={stop}>
            <Square size={13} aria-hidden="true" /> {tr("停止生成")}
          </button>
        ) : (
          <button type="button" className="btn" onClick={() => void send()} disabled={busy}>
            <Send size={13} aria-hidden="true" /> {tr("发送")}
          </button>
        )}
      </div>
    </div>
  );
}
