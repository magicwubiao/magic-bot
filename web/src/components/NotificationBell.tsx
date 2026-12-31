import { t as tr } from "../i18n";
import { useCallback, useEffect, useRef, useState } from "react";
import { Bell, Check, Trash2 } from "lucide-react";
import { api, errMsg } from "../api";
import { useApp } from "../context";
import { fmtRelative, fmtTime } from "../utils";

interface Notification {
  id: string;
  kind: string;
  title: string;
  body?: string;
  link?: string;
  created_at: string;
}

export function NotificationBell() {
  const { toast, navigate } = useApp();
  const [items, setItems] = useState<Notification[]>([]);
  const [unread, setUnread] = useState(0);
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState("");
  const wrapRef = useRef<HTMLDivElement | null>(null);

  const load = useCallback(async () => {
    try {
      const data = await api<{ notifications?: Notification[]; unread?: number }>("/api/notifications");
      setItems(data.notifications || []);
      setUnread(data.unread || 0);
    } catch {
      /* notifications are best-effort */
    }
  }, []);

  useEffect(() => {
    void load();
    let es: EventSource | null = null;
    try {
      es = new EventSource("/api/notifications/stream");
      es.addEventListener("ready", (ev) => {
        try {
          const data = JSON.parse((ev as MessageEvent).data || "{}");
          setUnread(Number(data.unread || 0));
        } catch {
          /* ignore malformed event */
        }
      });
      es.addEventListener("notification", (ev) => {
        try {
          const n = JSON.parse((ev as MessageEvent).data) as Notification;
          setItems((prev) => [...prev.slice(-99), n]);
          setUnread((u) => u + 1);
          toast(n.body ? tr("{title}：{body}", { title: n.title, body: n.body }) : n.title);
        } catch {
          /* ignore malformed event */
        }
      });
    } catch {
      /* EventSource unavailable: polling fallback below */
    }
    const timer = window.setInterval(() => {
      if (!es || es.readyState === 2) void load();
    }, 30000);
    return () => {
      window.clearInterval(timer);
      es?.close();
    };
  }, [load, toast]);

  useEffect(() => {
    if (!open) return;
    const onDoc = (e: MouseEvent) => {
      if (wrapRef.current && !wrapRef.current.contains(e.target as Node)) setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    document.addEventListener("mousedown", onDoc);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDoc);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);

  function toggle() {
    setOpen((v) => !v);
  }

  async function markAllRead() {
    if (busy || unread === 0) return;
    setBusy("all");
    try {
      await api("/api/notifications/read", { method: "POST", body: {} });
      setUnread(0);
      await load();
    } catch (e) {
      toast(tr("标记已读失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setBusy("");
    }
  }

  async function markOneRead(n: Notification) {
    if (busy) return;
    setBusy("r:" + n.id);
    try {
      await api("/api/notifications/" + encodeURIComponent(n.id) + "/read", {
        method: "POST",
        body: {},
      });
      await load();
    } catch (e) {
      toast(tr("标记已读失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setBusy("");
    }
  }

  async function removeOne(n: Notification) {
    if (busy) return;
    setBusy("d:" + n.id);
    try {
      await api("/api/notifications/" + encodeURIComponent(n.id), { method: "DELETE" });
      setItems((prev) => prev.filter((x) => x.id !== n.id));
      await load();
    } catch (e) {
      toast(tr("删除通知失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setBusy("");
    }
  }

  function openItem(n: Notification) {
    setOpen(false);
    if (n.link) navigate(n.link);
  }

  return (
    <div className="notif-wrap" ref={wrapRef}>
      <button
        type="button"
        className="icon-btn notif-btn"
        title={tr("通知")}
        aria-label={unread > 0 ? tr("通知，{unread} 条未读", { unread: unread }) : tr("通知")}
        aria-haspopup="true"
        aria-expanded={open}
        onClick={toggle}
      >
        <Bell size={16} />
        {unread > 0 ? <span className="notif-dot">{unread > 99 ? "99+" : unread}</span> : null}
      </button>
      {open ? (
        <div className="notif-panel" role="menu" aria-label={tr("通知列表")}>
          <div className="notif-head">
            <strong>{tr("通知")}</strong>
            <div className="nowrap">
              <span className="muted">{items.length ? tr("{n} 条", { n: items.length }) : ""}</span>{" "}
              <button
                type="button"
                className="link-btn"
                disabled={busy === "all" || unread === 0}
                onClick={() => void markAllRead()}
              >
                {tr("全部已读")}
              </button>
            </div>
          </div>
          {items.length === 0 ? (
            <div className="notif-empty">{tr("暂无通知")}</div>
          ) : (
            <div className="notif-list">
              {items
                .slice()
                .reverse()
                .map((n) => (
                  <div key={n.id} className="notif-row">
                    <button
                      type="button"
                      className="notif-item"
                      role="menuitem"
                      onClick={() => openItem(n)}
                    >
                      <div className="notif-title">{n.title}</div>
                      {n.body ? <div className="notif-body">{n.body}</div> : null}
                      <div className="notif-time" title={fmtTime(n.created_at)}>
                        {fmtRelative(n.created_at) || new Date(n.created_at).toLocaleString()}
                      </div>
                    </button>
                    <div className="notif-actions">
                      <button
                        type="button"
                        className="history-act"
                        title={tr("标记已读")}
                        aria-label={tr("标记已读")}
                        disabled={busy === "r:" + n.id}
                        onClick={() => void markOneRead(n)}
                      >
                        <Check size={13} />
                      </button>
                      <button
                        type="button"
                        className="history-act danger"
                        title={tr("删除通知")}
                        aria-label={tr("删除通知")}
                        disabled={busy === "d:" + n.id}
                        onClick={() => void removeOne(n)}
                      >
                        <Trash2 size={13} />
                      </button>
                    </div>
                  </div>
                ))}
            </div>
          )}
        </div>
      ) : null}
    </div>
  );
}
