import { t as tr } from "../i18n";
import { useEffect, useState } from "react";
import { api, errMsg } from "../api";
import { useApp } from "../context";

export function GroupPage() {
  const { bots, loadBots, toast } = useApp();
  const [selected, setSelected] = useState<string[]>([]);
  const [groupId, setGroupId] = useState("default");
  const [message, setMessage] = useState("");
  const [reply, setReply] = useState("");
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    void loadBots();
  }, [loadBots]);

  useEffect(() => {
    if (!selected.length && bots.length) setSelected(bots.map((b) => b.name));
    // Only initialise once when bots arrive; keep user's manual choices afterwards.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [bots.length]);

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
    setBusy(true);
    try {
      const d = await api<{ reply?: string }>("/api/group/chat", {
        method: "POST",
        body: { group_id: groupId.trim() || "default", bots: selected, message: msg },
      });
      setReply((d && d.reply) || "");
    } catch (e) {
      toast(tr("发送失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="panel">
      <div className="panel-head">
        <h2>{tr("多 Bot 群聊")}</h2>
      </div>
      <p className="panel-sub">
        {tr("每个机器人依次看到用户消息与前面机器人已给出的回复（最多 8 个机器人）；单个机器人回复时也可通过 ask_bot 工具向其他机器人咨询。")}</p>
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
      <div className="field">
        <label htmlFor="grpMsg">{tr("消息")}</label>
        <textarea
          id="grpMsg"
          placeholder={tr("向多个机器人提问…")}
          value={message}
          onChange={(e) => setMessage(e.target.value)}
        />
      </div>
      <button type="button" className="btn" onClick={() => void send()} disabled={busy}>
        {busy ? tr("生成中…") : tr("发送")}
      </button>
      {reply ? (
        <div className="panel" style={{ marginTop: 14, boxShadow: "none" }}>
          <pre style={{ whiteSpace: "pre-wrap", margin: 0, font: "inherit" }}>{reply}</pre>
        </div>
      ) : null}
    </div>
  );
}
