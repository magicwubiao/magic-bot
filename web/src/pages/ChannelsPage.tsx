import { t as tr } from "../i18n";
import { useEffect, useState } from "react";
import { api, errMsg } from "../api";
import { useApp } from "../context";

interface ChannelInfo {
  name: string;
  kind: string;
  enabled: boolean;
  bot?: string;
  endpoint?: string;
  detail?: string;
}

export function ChannelsPage() {
  const { toast } = useApp();
  const [channels, setChannels] = useState<ChannelInfo[]>([]);
  const [loading, setLoading] = useState(true);
  const [copied, setCopied] = useState("");

  useEffect(() => {
    api<{ channels?: ChannelInfo[] }>("/api/channels")
      .then((d) => setChannels(d.channels || []))
      .catch((e) => toast(tr("加载失败：{error}", { error: errMsg(e) }), true))
      .finally(() => setLoading(false));
  }, [toast]);

  async function copy(text: string, key: string) {
    try {
      await navigator.clipboard.writeText(text);
      setCopied(key);
      window.setTimeout(() => setCopied(""), 1500);
    } catch {
      toast(tr("复制失败，请手动选择文本复制"), true);
    }
  }

  return (
    <div className="panel">
      <div className="panel-head">
        <h2>{tr("消息渠道")}</h2>
        <span className="muted">{tr("{n} 个已启用", { n: channels.filter((c) => c.enabled).length })}</span>
      </div>
      <p className="panel-sub">
        {tr("渠道在 config.json 的 gateway 段中配置，修改后重启服务生效。此处展示各渠道的启用状态、绑定的机器人与回调地址（不显示任何密钥）。")}</p>
      {loading ? (
        <div className="loading">{tr("加载中…")}</div>
      ) : channels.length === 0 ? (
        <div className="empty">{tr("服务端未返回渠道信息")}</div>
      ) : (
        <div className="channel-list">
          {channels.map((c) => (
            <div className="channel-card" key={c.name}>
              <div style={{ minWidth: 0 }}>
                <div className="k">
                  {c.name}{" "}
                  <span className={"badge " + (c.enabled ? "ok" : "")}>
                    {c.enabled ? tr("已启用") : tr("未启用")}
                  </span>{" "}
                  <span className="badge">{c.kind}</span>
                </div>
                <div className="sub">
                  {c.detail || ""}
                  {c.bot ? " · " + tr("机器人：{bot}", { bot: c.bot }) : ""}
                </div>
                {c.endpoint ? (
                  <div className="sub" style={{ marginTop: 6 }}>
                    <code>{c.endpoint}</code>{" "}
                    <button
                      type="button"
                      className="link-btn"
                      onClick={() => void copy(c.endpoint || "", c.name)}
                    >
                      {copied === c.name ? tr("已复制") : tr("复制")}
                    </button>
                  </div>
                ) : null}
              </div>
            </div>
          ))}
        </div>
      )}
      <div className="note" style={{ marginTop: 14 }}>
        {tr("Telegram 使用长轮询，无需公网回调地址；飞书 / 钉钉 / Slack 需要把上方回调地址填入各自平台的事件订阅配置；邮箱渠道使用 IMAP/SMTP。")}
      </div>
    </div>
  );
}
