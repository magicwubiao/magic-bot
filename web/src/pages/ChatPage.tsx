import { useEffect, useRef, useState } from "react";
import type { FormEvent, ChangeEvent, KeyboardEvent } from "react";
import {
  ArrowUp,
  FileText,
  Image as ImageIcon,
  Languages,
  Loader2,
  Mic,
  PenLine,
  Sparkles,
  Square,
  Trash2,
} from "lucide-react";
import { api, errMsg, uploadForm } from "../api";
import { useApp } from "../context";
import { imageFileToDataURL, mediaErr } from "../utils";
import { LogoMark } from "../components/Logo";

interface ChatMsg {
  role: "user" | "assistant";
  content: string;
  images?: string[];
  streaming?: boolean;
}

interface SessionEntry {
  id: string;
  raw: string;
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

export function resetChatCache() {
  chatCache.bot = "";
  chatCache.session = "default";
  chatCache.messages = [];
}

const MAX_IMAGES = 4;

export function ChatPage() {
  const { bots, loadBots, user, toast } = useApp();
  const [bot, setBotState] = useState(chatCache.bot);
  const [session, setSessionState] = useState(chatCache.session || "default");
  const [messages, setMessagesState] = useState<ChatMsg[]>(chatCache.messages);
  const [sessions, setSessions] = useState<SessionEntry[]>([]);
  const [text, setText] = useState("");
  const [images, setImages] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  const [recording, setRecording] = useState(false);
  const [transcribing, setTranscribing] = useState(false);

  const taRef = useRef<HTMLTextAreaElement | null>(null);
  const fileRef = useRef<HTMLInputElement | null>(null);
  const msgsRef = useRef<HTMLDivElement | null>(null);
  const recorderRef = useRef<MediaRecorder | null>(null);
  const streamRef = useRef<MediaStream | null>(null);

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

  useEffect(() => {
    const ta = taRef.current;
    if (!ta) return;
    ta.style.height = "auto";
    ta.style.height = Math.min(180, ta.scrollHeight) + "px";
  }, [text]);

  useEffect(() => {
    const box = msgsRef.current;
    if (box) box.scrollTop = box.scrollHeight;
  }, [messages]);

  useEffect(() => {
    const onNewChat = () => {
      commitMessages(() => []);
      setSession("s-" + Date.now().toString(36));
      setText("");
      setImages([]);
      taRef.current?.focus();
      toast("已开始新对话");
    };
    window.addEventListener("mb:new-chat", onNewChat);
    return () => window.removeEventListener("mb:new-chat", onNewChat);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [toast]);

  useEffect(() => {
    let alive = true;
    if (!bot) {
      setSessions([]);
      return;
    }
    api<{ sessions?: Array<{ id: string; messages: number; updated_at: string }> }>(
      "/api/sessions?bot=" + encodeURIComponent(bot) + "&limit=30",
    )
      .then((data) => {
        if (!alive) return;
        const uid = user ? user.id : 0;
        const prefix = "http:u" + uid + ":";
        setSessions(
          (data.sessions || []).map((s) => {
            let id = s.id || "";
            if (uid > 0 && id.startsWith(prefix)) id = id.slice(prefix.length);
            return { id, raw: s.id, messages: s.messages, updated_at: s.updated_at };
          }),
        );
      })
      .catch(() => {
        /* session list is best-effort */
      });
    return () => {
      alive = false;
    };
  }, [bot, user, busy]);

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
    };
  }, []);

  async function loadSession(rawId: string, shortId: string) {
    try {
      const detail = await api<{ messages?: Array<{ role: string; content: string }> }>(
        "/api/sessions/" + encodeURIComponent(rawId) + "?bot=" + encodeURIComponent(bot),
      );
      setSession(shortId);
      commitMessages(() =>
        (detail.messages || []).map((m) => ({
          role: m.role === "user" ? "user" : "assistant",
          content: m.content,
        })),
      );
    } catch (e) {
      toast("加载会话失败：" + errMsg(e), true);
    }
  }

  async function resetSession() {
    try {
      await api("/api/reset", { method: "POST", body: { session_id: session, bot } });
      commitMessages(() => []);
      toast("会话已清空");
    } catch (e) {
      toast("清空失败：" + errMsg(e), true);
    }
  }

  async function onPickImages(ev: ChangeEvent<HTMLInputElement>) {
    const files = Array.from(ev.target.files || []);
    ev.target.value = "";
    if (!files.length) return;
    const room = MAX_IMAGES - images.length;
    if (room <= 0) {
      toast("最多附带 4 张图片", true);
      return;
    }
    const chosen = files.slice(0, room);
    for (const f of chosen) {
      if (f.size > 20 * 1024 * 1024) {
        toast("图片过大（单张上限 20 MB）：" + f.name, true);
        return;
      }
    }
    try {
      const urls = await Promise.all(chosen.map((f) => imageFileToDataURL(f)));
      setImages((prev) => [...prev, ...urls].slice(0, MAX_IMAGES));
    } catch (e) {
      toast("处理图片失败：" + errMsg(e), true);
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
      toast("当前浏览器不支持录音", true);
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
            toast("没有识别到语音内容");
          }
        } catch (e) {
          toast("语音识别失败：" + mediaErr(e), true);
        } finally {
          setTranscribing(false);
        }
      };
      recorderRef.current = rec;
      rec.start();
      setRecording(true);
    } catch (e) {
      toast("无法访问麦克风：" + errMsg(e), true);
    }
  }

  async function send() {
    const content = text.trim();
    if ((!content && images.length === 0) || busy) return;
    const imgs = images.slice();
    setBusy(true);
    setText("");
    setImages([]);
    const userMsg: ChatMsg = { role: "user", content, images: imgs.length ? imgs : undefined };
    const assistantMsg: ChatMsg = { role: "assistant", content: "", streaming: true };
    commitMessages((prev) => [...prev, userMsg, assistantMsg]);

    const updateLast = (fn: (m: ChatMsg) => ChatMsg) => {
      commitMessages((prev) => {
        if (!prev.length) return prev;
        const next = prev.slice();
        const last = next[next.length - 1];
        if (last.role !== "assistant") return prev;
        next[next.length - 1] = fn(last);
        return next;
      });
    };

    try {
      const res = await fetch("/api/chat/stream", {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          text: content,
          session_id: session || "default",
          bot,
          images: imgs.length ? imgs : undefined,
        }),
      });
      if (!res.ok) {
        const raw = await res.text();
        let msg = "HTTP " + res.status;
        try {
          const ej = JSON.parse(raw);
          if (ej && ej.error) msg = typeof ej.error === "string" ? ej.error : ej.error.message || msg;
        } catch {
          /* keep default */
        }
        throw new Error(msg);
      }
      const reader = res.body?.getReader();
      if (!reader) throw new Error("浏览器不支持流式响应");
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
              updateLast((m) => ({ ...m, content: (m.content ? m.content + "\n" : "") + "⚠ " + obj.error }));
            } else if (obj.done && typeof obj.reply === "string") {
              updateLast((m) => ({ ...m, content: obj.reply }));
            }
          }
        }
      }
      updateLast((m) => (m.content ? m : { ...m, content: "（空回复）" }));
    } catch (e) {
      updateLast((m) => ({
        ...m,
        content: (m.content ? m.content + "\n" : "") + "请求失败：" + errMsg(e),
      }));
    } finally {
      updateLast((m) => ({ ...m, streaming: false }));
      setBusy(false);
    }
  }

  function onSubmit(ev: FormEvent) {
    ev.preventDefault();
    void send();
  }

  function onKeyDown(ev: KeyboardEvent<HTMLTextAreaElement>) {
    if (ev.key === "Enter" && !ev.shiftKey && !ev.nativeEvent.isComposing) {
      ev.preventDefault();
      void send();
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

  return (
    <div className="chat-wrap">
      <div className="chat-head">
        <div className="chat-head-left">
          <span className="bot-pill" title="选择机器人">
            <span className="bot-dot" />
            <select id="chatBot" value={bot} onChange={(e) => setBot(e.target.value)}>
              {bots.length ? (
                bots.map((b) => (
                  <option key={b.name} value={b.name}>
                    {b.name}
                    {b.model ? ` · ${b.model}` : ""}
                  </option>
                ))
              ) : (
                <option value="">（无机器人）</option>
              )}
            </select>
          </span>

          <select
            id="chatHistory"
            className="ghost-select"
            value=""
            title="加载历史会话"
            onChange={(e) => {
              const id = e.target.value;
              if (!id) return;
              const entry = sessions.find((s) => s.id === id);
              if (entry) void loadSession(entry.raw, entry.id);
            }}
          >
            <option value="">历史会话…</option>
            {sessions.map((s) => (
              <option key={s.raw} value={s.id}>
                {s.id}（{s.messages} 条）
              </option>
            ))}
          </select>

          <input
            id="chatSession"
            className="session-input"
            title="会话 ID"
            aria-label="会话 ID"
            value={session}
            maxLength={64}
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
          title="清空当前会话"
          aria-label="清空当前会话"
          onClick={() => void resetSession()}
        >
          <Trash2 size={15} />
        </button>
      </div>

      <div id="chatMsgs" className="chat-body" ref={msgsRef}>
        {messages.length === 0 ? (
          <div className="chat-hero">
            <div className="hero-mark">
              <div className="hero-mark-inner">
                <LogoMark tile={false} />
              </div>
            </div>
            <h2 className="hero-title">有什么可以帮你？</h2>
            <p className="hero-sub">
              Magic Bot 可以对话、调用工具、检索知识库，并连接你的工作区。试试下面的问题，或直接输入。
            </p>
            <div className="chips">
              {SUGGESTIONS.map((s) => {
                const Icon = s.icon;
                return (
                  <button
                    key={s.text}
                    type="button"
                    className="chip"
                    onClick={() => applySuggestion(s.text)}
                  >
                    <Icon size={14} />
                    {s.text}
                  </button>
                );
              })}
            </div>
          </div>
        ) : (
          messages.map((m, i) => (
            <div key={i} className={"msg-row " + (m.role === "user" ? "user" : "assistant")}>
              {m.role === "assistant" ? (
                <div className="msg-avatar" aria-hidden="true">
                  <span style={{ width: 16, height: 16, display: "inline-flex", color: "var(--muted)" }}>
                    <LogoMark tile={false} />
                  </span>
                </div>
              ) : null}
              <div
                className={
                  "msg " + (m.role === "user" ? "user" : "assistant") + (m.streaming ? " streaming" : "")
                }
              >
                {m.images && m.images.length ? (
                  <div className="msg-imgs">
                    {m.images.map((src, j) => (
                      <img key={j} src={src} alt={`上传图片 ${j + 1}`} />
                    ))}
                  </div>
                ) : null}
                {m.content}
              </div>
            </div>
          ))
        )}
      </div>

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
                  <img src={src} alt={`待发送图片 ${i + 1}`} />
                  <button type="button" title="移除" onClick={() => removeImage(i)}>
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
                ? "正在识别语音…"
                : busy
                  ? "正在生成回复…"
                  : "输入消息，或描述你想完成的任务…"
            }
            value={text}
            onChange={(e) => setText(e.target.value)}
            onKeyDown={onKeyDown}
          />

          <div className="composer-bar">
            <button
              type="button"
              className="icon-btn"
              title="添加图片（最多 4 张）"
              aria-label="添加图片"
              onClick={() => fileRef.current?.click()}
              disabled={busy}
            >
              <ImageIcon size={17} />
            </button>
            <button
              type="button"
              className={"icon-btn" + (recording ? " rec" : "")}
              title={recording ? "停止录音" : "语音输入"}
              aria-label={recording ? "停止录音" : "语音输入"}
              onClick={() => void toggleRecording()}
              disabled={transcribing || busy}
            >
              {recording ? <Square size={15} /> : <Mic size={17} />}
            </button>
            {transcribing ? <span className="muted" style={{ fontSize: 12 }}>识别中…</span> : null}
            {recording ? <span className="muted" style={{ fontSize: 12 }}>录音中…</span> : null}
            <span className="spacer" />
            <button
              className="send-btn"
              type="submit"
              id="chatSend"
              title={busy ? "生成中…" : "发送"}
              aria-label="发送"
              disabled={!canSend}
            >
              {busy ? <Loader2 size={16} className="spin" /> : <ArrowUp size={17} />}
            </button>
          </div>
        </form>
        <div className="composer-hint">
          Enter 发送 · Shift+Enter 换行 · 支持图片与语音输入（语音需服务端配置 stt_model）
        </div>
      </div>
    </div>
  );
}
