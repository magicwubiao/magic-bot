import { t as tr } from "../i18n";
import { useEffect, useRef, useState } from "react";
import type { FormEvent, ChangeEvent, KeyboardEvent as ReactKeyboardEvent } from "react";
import {
  AlertCircle,
  ArrowDown,
  ArrowUp,
  Check,
  ChevronDown,
  Copy,
  FileText,
  Image as ImageIcon,
  Languages,
  Mic,
  Pencil,
  PenLine,
  RefreshCw,
  Sparkles,
  Square,
  Trash2,
} from "lucide-react";
import { api, errMsg, uploadForm } from "../api";
import { useApp } from "../context";
import { copyText, fmtRelative, imageFileToDataURL, mediaErr } from "../utils";
import { LogoMark } from "../components/Logo";
import { Dropdown } from "../components/Dropdown";
import { Markdown } from "../components/Markdown";
import { confirmDialog, promptDialog } from "../components/Dialog";

interface ChatMsg {
  role: "user" | "assistant";
  content: string;
  images?: string[];
  streaming?: boolean;
  error?: string;
  aborted?: boolean;
}

interface SessionEntry {
  id: string;
  raw: string;
  title: string;
  messages: number;
  updated_at: string;
}

const SUGGESTIONS = [
  { icon: PenLine, text: "帮我起草一份本周工作周报" },
  { icon: FileText, text: "总结一下我上传的文档要点" },
  { icon: Languages, text: "把这段话润色并翻译成英文" },
  { icon: Sparkles, text: "给我三个可落地的活动创意" },
];

// Kept at module level so switching console views preserves the conversation
// within the same signed-in account. Cleared on logout / account switch.
const chatCache: { bot: string; session: string; messages: ChatMsg[] } = {
  bot: "",
  session: "default",
  messages: [],
};

// Unsent drafts per bot + session so switching sessions never loses typing.
const drafts = new Map<string, string>();

function draftKeyOf(bot: string, session: string): string {
  return bot + "\u0000" + (session || "default");
}

export function resetChatCache() {
  chatCache.bot = "";
  chatCache.session = "default";
  chatCache.messages = [];
  drafts.clear();
}

/** Reset the cached conversation before the chat view mounts (e.g. from the sidebar). */
export function beginNewChat() {
  chatCache.session = "s-" + Date.now().toString(36);
  chatCache.messages = [];
}

const MAX_IMAGES = 4;

export function ChatPage() {
  const { bots, loadBots, user, toast } = useApp();
  const [bot, setBotState] = useState(chatCache.bot);
  const [session, setSessionState] = useState(chatCache.session || "default");
  const [messages, setMessagesState] = useState<ChatMsg[]>(() => {
    // A previous view may have unmounted mid-stream; normalize leftovers.
    const list = chatCache.messages.map((m) =>
      m.streaming ? { ...m, streaming: false, aborted: true } : m,
    );
    chatCache.messages = list;
    return list;
  });
  const [sessions, setSessions] = useState<SessionEntry[]>([]);
  const [text, setText] = useState<string>(
    () => drafts.get(draftKeyOf(chatCache.bot, chatCache.session || "default")) || "",
  );
  const [images, setImages] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  const [sessionLoading, setSessionLoading] = useState(false);
  const [recording, setRecording] = useState(false);
  const [transcribing, setTranscribing] = useState(false);
  const [copiedIdx, setCopiedIdx] = useState<number | null>(null);
  const [atBottom, setAtBottom] = useState(true);
  const [histOpen, setHistOpen] = useState(false);
  const [histQuery, setHistQuery] = useState("");
  const [sessionTotal, setSessionTotal] = useState(0);
  const [sessionsBusy, setSessionsBusy] = useState(false);
  const [sessionTick, setSessionTick] = useState(0);

  const taRef = useRef<HTMLTextAreaElement | null>(null);
  const histRef = useRef<HTMLDivElement | null>(null);
  const fileRef = useRef<HTMLInputElement | null>(null);
  const msgsRef = useRef<HTMLDivElement | null>(null);
  const recorderRef = useRef<MediaRecorder | null>(null);
  const streamRef = useRef<MediaStream | null>(null);
  const abortRef = useRef<AbortController | null>(null);
  const stickRef = useRef(true);
  const draftKeyRef = useRef(draftKeyOf(chatCache.bot, chatCache.session || "default"));
  const copyTimerRef = useRef<number | undefined>(undefined);

  function setBot(next: string) {
    chatCache.bot = next;
    setBotState(next);
  }
  function setSession(next: string) {
    chatCache.session = next;
    setSessionState(next);
  }
  function commitMessages(fn: (prev: ChatMsg[]) => ChatMsg[]) {
    setMessagesState((prev) => {
      const next = fn(prev);
      chatCache.messages = next;
      return next;
    });
  }

  useEffect(() => {
    void loadBots();
  }, [loadBots]);

  useEffect(() => {
    if (!bot && bots.length) {
      const def = bots.find((b) => b.default) || bots[0];
      if (def) setBot(def.name);
    }
  }, [bots, bot]);

  // Persist the draft for the active bot/session and restore when it changes.
  const draftKey = draftKeyOf(bot, session);
  useEffect(() => {
    if (draftKeyRef.current !== draftKey) {
      drafts.set(draftKeyRef.current, text);
      draftKeyRef.current = draftKey;
      setText(drafts.get(draftKey) || "");
    } else {
      drafts.set(draftKey, text);
    }
  }, [draftKey, text]);

  useEffect(() => {
    const ta = taRef.current;
    if (!ta) return;
    ta.style.height = "auto";
    ta.style.height = Math.min(180, ta.scrollHeight) + "px";
  }, [text]);

  useEffect(() => {
    const box = msgsRef.current;
    if (box && stickRef.current) box.scrollTop = box.scrollHeight;
  }, [messages]);

  useEffect(() => {
    const onNewChat = () => {
      abortRef.current?.abort();
      stickRef.current = true;
      setAtBottom(true);
      beginNewChat();
      commitMessages(() => []);
      setSession(chatCache.session);
      setImages([]);
      window.setTimeout(() => taRef.current?.focus(), 0);
      toast(tr("已开始新对话"));
    };
    window.addEventListener("mb:new-chat", onNewChat);
    return () => window.removeEventListener("mb:new-chat", onNewChat);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [toast]);

  function mapSessionList(list: Array<{ id: string; title?: string; messages: number; updated_at: string }>): SessionEntry[] {
    const uid = user ? user.id : 0;
    const prefix = "http:u" + uid + ":";
    return list.map((s) => {
      let id = s.id || "";
      if (uid > 0 && id.startsWith(prefix)) id = id.slice(prefix.length);
      return { id, raw: s.id, title: s.title || "", messages: s.messages, updated_at: s.updated_at };
    });
  }

  useEffect(() => {
    let alive = true;
    if (!bot) {
      setSessions([]);
      setSessionTotal(0);
      return;
    }
    const q = histQuery.trim();
    const timer = window.setTimeout(
      () => {
        api<{ sessions?: Array<{ id: string; title?: string; messages: number; updated_at: string }>; total?: number }>(
          "/api/sessions?bot=" +
            encodeURIComponent(bot) +
            "&limit=30&q=" +
            encodeURIComponent(q),
        )
          .then((data) => {
            if (!alive) return;
            setSessions(mapSessionList(data.sessions || []));
            setSessionTotal(typeof data.total === "number" ? data.total : (data.sessions || []).length);
          })
          .catch(() => {
            /* session list is best-effort */
          });
      },
      q ? 250 : 0,
    );
    return () => {
      alive = false;
      window.clearTimeout(timer);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [bot, user, busy, histQuery, sessionTick]);

  useEffect(() => {
    if (!histOpen) return;
    const onPointerDown = (ev: MouseEvent | TouchEvent) => {
      if (histRef.current && !histRef.current.contains(ev.target as Node)) setHistOpen(false);
    };
    const onKeyDown = (ev: KeyboardEvent) => {
      if (ev.key === "Escape") setHistOpen(false);
    };
    document.addEventListener("mousedown", onPointerDown);
    document.addEventListener("touchstart", onPointerDown);
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("mousedown", onPointerDown);
      document.removeEventListener("touchstart", onPointerDown);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, [histOpen]);

  useEffect(() => {
    return () => {
      const rec = recorderRef.current;
      if (rec && rec.state !== "inactive") {
        rec.onstop = null;
        try {
          rec.stop();
        } catch {
          /* ignore */
        }
      }
      recorderRef.current = null;
      if (streamRef.current) {
        streamRef.current.getTracks().forEach((t) => t.stop());
        streamRef.current = null;
      }
      abortRef.current?.abort();
      if (copyTimerRef.current) window.clearTimeout(copyTimerRef.current);
    };
  }, []);

  async function loadSession(rawId: string, shortId: string) {
    if (sessionLoading) return;
    setSessionLoading(true);
    try {
      const detail = await api<{ messages?: Array<{ role: string; content: string }> }>(
        "/api/sessions/" + encodeURIComponent(rawId) + "?bot=" + encodeURIComponent(bot),
      );
      setSession(shortId);
      stickRef.current = true;
      setAtBottom(true);
      commitMessages(() =>
        (detail.messages || []).map((m) => ({
          role: m.role === "user" ? "user" : "assistant",
          content: m.content,
        })),
      );
    } catch (e) {
      toast(tr("加载会话失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setSessionLoading(false);
    }
  }

  async function loadMoreSessions() {
    if (!bot || sessionsBusy) return;
    setSessionsBusy(true);
    try {
      const q = histQuery.trim();
      const data = await api<{ sessions?: Array<{ id: string; title?: string; messages: number; updated_at: string }>; total?: number }>(
        "/api/sessions?bot=" +
          encodeURIComponent(bot) +
          "&limit=30&offset=" +
          sessions.length +
          "&q=" +
          encodeURIComponent(q),
      );
      const more = mapSessionList(data.sessions || []);
      setSessions((prev) => {
        const seen = new Set(prev.map((x) => x.raw));
        return [...prev, ...more.filter((x) => !seen.has(x.raw))];
      });
      setSessionTotal(typeof data.total === "number" ? data.total : sessions.length + more.length);
    } catch (e) {
      toast(tr("加载失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setSessionsBusy(false);
    }
  }

  async function renameSession(s: SessionEntry) {
    const raw = await promptDialog({
      title: tr("重命名会话"),
      message: tr("输入新的会话标题（留空恢复默认标题）："),
      label: tr("标题"),
      defaultValue: s.title,
      confirmText: tr("保存"),
    });
    if (raw === null) return;
    try {
      await api("/api/sessions/" + encodeURIComponent(s.raw) + "?bot=" + encodeURIComponent(bot), {
        method: "PATCH",
        body: { title: raw.trim() },
      });
      toast(tr("会话已重命名"));
      setSessionTick((v) => v + 1);
    } catch (e) {
      toast(tr("重命名失败：{error}", { error: errMsg(e) }), true);
    }
  }

  async function deleteSession(s: SessionEntry) {
    const ok = await confirmDialog({
      title: tr("删除会话"),
      message: tr("删除会话「{title}」？此操作不可恢复。", { title: s.title || s.id }),
      confirmText: tr("删除"),
      danger: true,
    });
    if (!ok) return;
    try {
      await api("/api/sessions/" + encodeURIComponent(s.raw) + "?bot=" + encodeURIComponent(bot), {
        method: "DELETE",
      });
      toast(tr("会话已删除"));
      if (session === s.id) {
        beginNewChat();
        commitMessages(() => []);
        setSession(chatCache.session);
      }
      setSessionTick((v) => v + 1);
    } catch (e) {
      toast(tr("删除失败：{error}", { error: errMsg(e) }), true);
    }
  }

  async function resetSession() {
    if (busy) return;
    const ok = await confirmDialog({
      title: tr("清空当前会话"),
      message: tr("确定清空当前会话的全部消息？此操作不可恢复。"),
      confirmText: tr("清空"),
      danger: true,
    });
    if (!ok) return;
    try {
      await api("/api/reset", { method: "POST", body: { session_id: session, bot } });
      commitMessages(() => []);
      stickRef.current = true;
      setAtBottom(true);
      toast(tr("会话已清空"));
    } catch (e) {
      toast(tr("清空失败：{error}", { error: errMsg(e) }), true);
    }
  }

  async function onPickImages(ev: ChangeEvent<HTMLInputElement>) {
    const files = Array.from(ev.target.files || []);
    ev.target.value = "";
    if (!files.length) return;
    const room = MAX_IMAGES - images.length;
    if (room <= 0) {
      toast(tr("最多附带 4 张图片"), true);
      return;
    }
    const chosen = files.slice(0, room);
    for (const f of chosen) {
      if (f.size > 20 * 1024 * 1024) {
        toast(tr("图片过大（单张上限 20 MB）：{name}", { name: f.name }), true);
        return;
      }
    }
    try {
      const urls = await Promise.all(chosen.map((f) => imageFileToDataURL(f)));
      setImages((prev) => [...prev, ...urls].slice(0, MAX_IMAGES));
    } catch (e) {
      toast(tr("处理图片失败：{error}", { error: errMsg(e) }), true);
    }
  }

  function removeImage(idx: number) {
    setImages((prev) => prev.filter((_, i) => i !== idx));
  }

  async function toggleRecording() {
    if (recording) {
      const rec = recorderRef.current;
      if (rec && rec.state !== "inactive") rec.stop();
      return;
    }
    if (!navigator.mediaDevices || typeof MediaRecorder === "undefined") {
      toast(tr("当前浏览器不支持录音"), true);
      return;
    }
    try {
      const stream = await navigator.mediaDevices.getUserMedia({ audio: true });
      streamRef.current = stream;
      const rec = new MediaRecorder(stream);
      const chunks: BlobPart[] = [];
      rec.ondataavailable = (ev) => {
        if (ev.data && ev.data.size) chunks.push(ev.data);
      };
      rec.onstop = async () => {
        const st = streamRef.current;
        if (st) st.getTracks().forEach((t) => t.stop());
        streamRef.current = null;
        recorderRef.current = null;
        setRecording(false);
        const blob = new Blob(chunks, { type: rec.mimeType || "audio/webm" });
        if (!blob.size) return;
        setTranscribing(true);
        try {
          const fd = new FormData();
          const ext = blob.type.includes("mp4") ? "m4a" : blob.type.includes("ogg") ? "ogg" : "webm";
          fd.append("file", blob, "voice." + ext);
          const data = await uploadForm<{ text?: string }>("/api/media/transcribe", fd);
          const recognized = (data.text || "").trim();
          if (recognized) {
            setText((prev) => (prev ? prev + " " : "") + recognized);
          } else {
            toast(tr("没有识别到语音内容"));
          }
        } catch (e) {
          toast(tr("语音识别失败：{error}", { error: mediaErr(e) }), true);
        } finally {
          setTranscribing(false);
        }
      };
      recorderRef.current = rec;
      rec.start();
      setRecording(true);
    } catch (e) {
      toast(tr("无法访问麦克风：{error}", { error: errMsg(e) }), true);
    }
  }

  async function streamReply(content: string, imgs: string[], userMsg: ChatMsg | null) {
    const controller = new AbortController();
    abortRef.current = controller;
    setBusy(true);
    stickRef.current = true;
    setAtBottom(true);
    const assistantMsg: ChatMsg = { role: "assistant", content: "", streaming: true };
    commitMessages((prev) => (userMsg ? [...prev, userMsg, assistantMsg] : [...prev, assistantMsg]));

    const updateLast = (fn: (m: ChatMsg) => ChatMsg) => {
      commitMessages((prev) => {
        const idx = prev.length - 1;
        if (idx < 0 || prev[idx].role !== "assistant") return prev;
        const next = prev.slice();
        next[idx] = fn(next[idx]);
        return next;
      });
    };

    let gotContent = false;
    // Put the prompt back so a failed attempt never forces retyping.
    const restoreInput = () => {
      if (!content && !imgs.length) return;
      setText((prev) => (prev ? prev : content));
      if (imgs.length) setImages((prev) => (prev.length ? prev : imgs));
    };
    try {
      const res = await fetch("/api/chat/stream", {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        signal: controller.signal,
        body: JSON.stringify({
          text: content,
          session_id: session || "default",
          bot,
          images: imgs.length ? imgs : undefined,
        }),
      });
      if (!res.ok) {
        const raw = await res.text();
        let msg = res.status === 401 ? tr("登录已过期，请重新登录") : tr("请求失败（HTTP {status}）", { status: res.status });
        try {
          const ej = JSON.parse(raw);
          if (ej && ej.error) msg = typeof ej.error === "string" ? ej.error : ej.error.message || msg;
        } catch {
          /* keep default */
        }
        throw new Error(msg);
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
              gotContent = true;
              updateLast((m) => ({ ...m, content: m.content + obj.delta }));
            } else if (obj.error) {
              updateLast((m) => ({ ...m, error: String(obj.error) }));
              if (!gotContent) restoreInput();
            } else if (obj.done && typeof obj.reply === "string") {
              gotContent = true;
              updateLast((m) => ({ ...m, content: obj.reply }));
            }
          }
        }
      }
      updateLast((m) => (m.content || m.error ? m : { ...m, content: tr("（空回复）") }));
    } catch (e) {
      if (controller.signal.aborted) {
        updateLast((m) => ({ ...m, aborted: true }));
      } else {
        const msg = errMsg(e);
        updateLast((m) => ({ ...m, error: msg }));
        if (!gotContent) restoreInput();
      }
    } finally {
      if (abortRef.current === controller) abortRef.current = null;
      updateLast((m) => ({ ...m, streaming: false }));
      setBusy(false);
    }
  }

  function send() {
    const content = text.trim();
    if ((!content && images.length === 0) || busy) return;
    const imgs = images.slice();
    setText("");
    setImages([]);
    const userMsg: ChatMsg = { role: "user", content, images: imgs.length ? imgs : undefined };
    void streamReply(content, imgs, userMsg);
  }

  function stop() {
    abortRef.current?.abort();
  }

  function regenerate() {
    if (busy) return;
    let idx = -1;
    for (let i = messages.length - 1; i >= 0; i--) {
      if (messages[i].role === "user") {
        idx = i;
        break;
      }
    }
    if (idx < 0) return;
    const userMsg = messages[idx];
    const trimmed = messages.slice(0, idx + 1);
    commitMessages(() => trimmed);
    void streamReply(userMsg.content, userMsg.images || [], null);
  }

  async function copyMessage(i: number, content: string) {
    const ok = await copyText(content);
    if (!ok) {
      toast(tr("复制失败，请手动选择文本复制"), true);
      return;
    }
    setCopiedIdx(i);
    if (copyTimerRef.current) window.clearTimeout(copyTimerRef.current);
    copyTimerRef.current = window.setTimeout(() => setCopiedIdx(null), 1600);
  }

  function onMsgsScroll() {
    const box = msgsRef.current;
    if (!box) return;
    const near = box.scrollHeight - box.scrollTop - box.clientHeight < 80;
    stickRef.current = near;
    setAtBottom(near);
  }

  function scrollToBottom(smooth = false) {
    const box = msgsRef.current;
    if (!box) return;
    stickRef.current = true;
    setAtBottom(true);
    if (smooth) box.scrollTo({ top: box.scrollHeight, behavior: "smooth" });
    else box.scrollTop = box.scrollHeight;
  }

  function onSubmit(ev: FormEvent) {
    ev.preventDefault();
    send();
  }

  function onKeyDown(ev: ReactKeyboardEvent<HTMLTextAreaElement>) {
    if (ev.key === "Enter" && !ev.shiftKey && !ev.nativeEvent.isComposing) {
      ev.preventDefault();
      send();
    }
  }

  function applySuggestion(value: string) {
    setText(value);
    requestAnimationFrame(() => {
      const ta = taRef.current;
      if (ta) {
        ta.focus();
        ta.setSelectionRange(value.length, value.length);
      }
    });
  }

  const canSend = !busy && (text.trim().length > 0 || images.length > 0);
  const hasUser = messages.some((m) => m.role === "user");
  const currentBot = bots.find((b) => b.name === bot);
  const botLabel = currentBot
    ? currentBot.name + (currentBot.model ? " · " + currentBot.model : "")
    : bot || tr("（无机器人）");

  return (
    <div className="chat-wrap">
      <div className="chat-head">
        <div className="chat-head-left">
          <Dropdown
            triggerClassName="bot-pill"
            title={tr("选择机器人")}
            ariaLabel={tr("选择机器人")}
            value={bot}
            options={
              bots.length
                ? bots.map((b) => ({
                    value: b.name,
                    label: b.name + (b.model ? " · " + b.model : ""),
                  }))
                : [{ value: "", label: tr("（无机器人）") }]
            }
            onSelect={(v) => setBot(v)}
            trigger={
              <>
                <span className="bot-dot" />
                <span className="bot-pill-label">{botLabel}</span>
                <ChevronDown size={13} className="dropdown-caret" aria-hidden="true" />
              </>
            }
          />

          <div
            className={"dropdown history-dropdown" + (histOpen ? " open" : "")}
            ref={histRef}
          >
            <button
              type="button"
              className="dropdown-trigger ghost-select"
              title={tr("加载历史会话")}
              aria-label={tr("加载历史会话")}
              aria-haspopup="listbox"
              aria-expanded={histOpen}
              disabled={busy || sessionLoading}
              onClick={() => setHistOpen((v) => !v)}
            >
              <span>{sessionLoading ? tr("加载中…") : tr("历史会话…")}</span>
              <ChevronDown size={13} className="dropdown-caret" aria-hidden="true" />
            </button>
            {histOpen ? (
              <div className="dropdown-menu history-menu" role="listbox" aria-label={tr("加载历史会话")}>
                <div className="history-search">
                  <input
                    value={histQuery}
                    placeholder={tr("搜索会话标题…")}
                    aria-label={tr("搜索会话标题…")}
                    onChange={(e) => setHistQuery(e.target.value)}
                    autoFocus
                  />
                </div>
                {sessions.length ? (
                  sessions.map((s) => {
                    const when = fmtRelative(s.updated_at);
                    const meta = [tr("{n} 条消息", { n: s.messages }), when].filter(Boolean).join(" · ");
                    return (
                      <div key={s.raw} className={"history-row" + (s.id === session ? " active" : "")}>
                        <button
                          type="button"
                          role="option"
                          aria-selected={s.id === session}
                          className={"dropdown-item" + (s.id === session ? " active" : "")}
                          onClick={() => {
                            setHistOpen(false);
                            void loadSession(s.raw, s.id);
                          }}
                        >
                          <span className="dropdown-item-text">
                            <span className="dropdown-item-label">{s.title || tr("（空会话）")}</span>
                            <span className="dropdown-item-hint">
                              {s.title ? meta : s.id ? s.id + " · " + meta : meta}
                            </span>
                          </span>
                          {s.id === session ? <Check size={13} aria-hidden="true" /> : null}
                        </button>
                        <button
                          type="button"
                          className="history-act"
                          title={tr("重命名会话")}
                          aria-label={tr("重命名会话")}
                          onClick={() => void renameSession(s)}
                        >
                          <Pencil size={13} />
                        </button>
                        <button
                          type="button"
                          className="history-act danger"
                          title={tr("删除会话")}
                          aria-label={tr("删除会话")}
                          onClick={() => void deleteSession(s)}
                        >
                          <Trash2 size={13} />
                        </button>
                      </div>
                    );
                  })
                ) : (
                  <div className="dropdown-empty">{tr("暂无历史会话")}</div>
                )}
                {sessions.length < sessionTotal ? (
                  <button
                    type="button"
                    className="dropdown-item history-more"
                    disabled={sessionsBusy}
                    onClick={() => void loadMoreSessions()}
                  >
                    <span className="dropdown-item-text">
                      <span className="dropdown-item-label">
                        {sessionsBusy
                          ? tr("加载中…")
                          : tr("加载更多（共 {n} 条）", { n: sessionTotal })}
                      </span>
                    </span>
                  </button>
                ) : null}
              </div>
            ) : null}
          </div>

          <input
            id="chatSession"
            className="session-input"
            title={tr("会话 ID")}
            aria-label={tr("会话 ID")}
            value={session}
            maxLength={64}
            disabled={busy || sessionLoading}
            onChange={(e) => setSession(e.target.value)}
            onBlur={(e) => {
              const v = e.target.value.trim() || "default";
              setSession(v);
            }}
          />
        </div>
        <button
          type="button"
          className="icon-btn danger"
          title={busy ? tr("生成中，请先停止生成") : tr("清空当前会话")}
          aria-label={tr("清空当前会话")}
          disabled={busy}
          onClick={() => void resetSession()}
        >
          <Trash2 size={15} />
        </button>
      </div>

      <div id="chatMsgs" className="chat-body" ref={msgsRef} onScroll={onMsgsScroll}>
        {messages.length === 0 ? (
          <div className="chat-hero">
            <div className="hero-mark">
              <div className="hero-mark-inner">
                <LogoMark tile={false} />
              </div>
            </div>
            <h2 className="hero-title">{tr("有什么可以帮你？")}</h2>
            <p className="hero-sub">
              {tr("Magic Bot 可以对话、调用工具、检索知识库，并连接你的工作区。试试下面的问题，或直接输入。")}</p>
            <div className="chips">
              {SUGGESTIONS.map((s) => {
                const Icon = s.icon;
                return (
                  <button
                    key={s.text}
                    type="button"
                    className="chip"
                    onClick={() => applySuggestion(tr(s.text))}
                  >
                    <Icon size={14} />
                    {tr(s.text)}
                  </button>
                );
              })}
            </div>
          </div>
        ) : (
          messages.map((m, i) => {
            const isLast = i === messages.length - 1;
            const isAssistant = m.role === "assistant";
            return (
              <div key={i} className={"msg-row " + (isAssistant ? "assistant" : "user")}>
                {isAssistant ? (
                  <div className="msg-avatar" aria-hidden="true">
                    <span
                      style={{ width: 16, height: 16, display: "inline-flex", color: "var(--muted)" }}
                    >
                      <LogoMark tile={false} />
                    </span>
                  </div>
                ) : null}
                <div
                  className={
                    "msg " + (isAssistant ? "assistant" : "user") + (m.streaming ? " streaming" : "")
                  }
                >
                  {m.images && m.images.length ? (
                    <div className="msg-imgs">
                      {m.images.map((src, j) => (
                        <img key={j} src={src} alt={tr("上传图片 {n}", { n: j + 1 })} />
                      ))}
                    </div>
                  ) : null}
                  {isAssistant ? (
                    <>
                      {m.content ? (
                        <Markdown text={m.content} caret={m.streaming && !!m.content} />
                      ) : null}
                      {m.streaming && !m.content && !m.error ? (
                        <span className="typing" aria-label={tr("正在生成回复")}>
                          <i />
                          <i />
                          <i />
                        </span>
                      ) : null}
                      {m.aborted ? <div className="msg-note">{tr("已停止生成")}</div> : null}
                      {m.error ? (
                        <div className="msg-error" role="alert">
                          <AlertCircle size={14} aria-hidden="true" />
                          <span>{m.error}</span>
                          {isLast && !busy && hasUser ? (
                            <button type="button" className="msg-retry" onClick={regenerate}>
                              {tr("重试")}</button>
                          ) : null}
                        </div>
                      ) : null}
                      {!m.streaming && m.content ? (
                        <div className="msg-actions">
                          <button
                            type="button"
                            title={tr("复制回复内容")}
                            onClick={() => void copyMessage(i, m.content)}
                          >
                            {copiedIdx === i ? <Check size={13} /> : <Copy size={13} />}
                            {copiedIdx === i ? tr("已复制") : tr("复制")}
                          </button>
                          {isLast && !busy && hasUser ? (
                            <button type="button" title={tr("重新生成回复")} onClick={regenerate}>
                              <RefreshCw size={13} />
                              {tr("重新生成")}</button>
                          ) : null}
                        </div>
                      ) : null}
                    </>
                  ) : (
                    m.content
                  )}
                </div>
              </div>
            );
          })
        )}
      </div>

      {messages.length > 0 && !atBottom ? (
        <button
          type="button"
          className="scroll-bottom"
          onClick={() => scrollToBottom(true)}
          title={tr("回到最新消息")}
        >
          <ArrowDown size={14} aria-hidden="true" />
          {tr("回到底部")}</button>
      ) : null}

      <div className="composer-wrap">
        <form className="composer" onSubmit={onSubmit}>
          <input
            ref={fileRef}
            type="file"
            accept="image/*"
            multiple
            style={{ display: "none" }}
            onChange={(e) => void onPickImages(e)}
          />

          {images.length ? (
            <div className="composer-attach">
              {images.map((src, i) => (
                <div className="thumb" key={i}>
                  <img src={src} alt={tr("待发送图片 {n}", { n: i + 1 })} />
                  <button type="button" title={tr("移除")} onClick={() => removeImage(i)}>
                    ×
                  </button>
                </div>
              ))}
            </div>
          ) : null}

          <textarea
            ref={taRef}
            id="chatText"
            className="composer-input"
            rows={1}
            placeholder={
              transcribing
                ? tr("正在识别语音…")
                : busy
                  ? tr("正在生成回复，可随时点击停止…")
                  : tr("输入消息，或描述你想完成的任务…")
            }
            value={text}
            onChange={(e) => setText(e.target.value)}
            onKeyDown={onKeyDown}
          />

          <div className="composer-bar">
            <button
              type="button"
              className="icon-btn"
              title={tr("添加图片（最多 4 张）")}
              aria-label={tr("添加图片")}
              onClick={() => fileRef.current?.click()}
              disabled={busy}
            >
              <ImageIcon size={17} />
            </button>
            <button
              type="button"
              className={"icon-btn" + (recording ? " rec" : "")}
              title={recording ? tr("停止录音") : tr("语音输入")}
              aria-label={recording ? tr("停止录音") : tr("语音输入")}
              onClick={() => void toggleRecording()}
              disabled={transcribing || busy}
            >
              {recording ? <Square size={15} /> : <Mic size={17} />}
            </button>
            {transcribing ? (
              <span className="muted" style={{ fontSize: 12 }}>
                {tr("识别中…")}</span>
            ) : null}
            {recording ? (
              <span className="muted" style={{ fontSize: 12 }}>
                {tr("录音中…")}</span>
            ) : null}
            <span className="spacer" />
            {busy ? (
              <button
                className="send-btn stop"
                type="button"
                id="chatSend"
                title={tr("停止生成")}
                aria-label={tr("停止生成")}
                onClick={stop}
              >
                <Square size={13} fill="currentColor" />
              </button>
            ) : (
              <button
                className="send-btn"
                type="submit"
                id="chatSend"
                title={canSend ? tr("发送（Enter）") : tr("输入消息后发送")}
                aria-label={tr("发送")}
                disabled={!canSend}
              >
                <ArrowUp size={17} />
              </button>
            )}
          </div>
        </form>
        <div className="composer-hint">
          {tr("Enter 发送 · Shift+Enter 换行 · Ctrl+K 命令面板 · 支持图片与语音输入")}</div>
      </div>
    </div>
  );
}
