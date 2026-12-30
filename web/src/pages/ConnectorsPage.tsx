import { t as tr } from "../i18n";
import { useCallback, useEffect, useState } from "react";
import { api, errMsg } from "../api";
import { useApp } from "../context";
import { fmtNum, fmtTime } from "../utils";
import { confirmDialog } from "../components/Dialog";

interface Provider {
  name: string;
  accounts?: string[];
  start_url: string;
}

interface Account {
  id: string | number;
  provider: string;
  account: string;
  scopes?: string;
  expires_at?: string;
}

export function ConnectorsPage() {
  const { toast } = useApp();
  const [providers, setProviders] = useState<Provider[]>([]);
  const [accounts, setAccounts] = useState<Account[]>([]);
  const [loading, setLoading] = useState(true);
  const [disconnecting, setDisconnecting] = useState("");

  const load = useCallback(async () => {
    try {
      const [p, a] = await Promise.all([
        api<{ providers?: Provider[] }>("/api/oauth/providers"),
        api<{ accounts?: Account[] }>("/api/oauth/accounts").catch(() => ({ accounts: [] })),
      ]);
      setProviders(p.providers || []);
      setAccounts(a.accounts || []);
    } catch (e) {
      toast(tr("加载失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setLoading(false);
    }
  }, [toast]);

  useEffect(() => {
    void load();
  }, [load]);

  async function disconnect(a: Account) {
    if (disconnecting) return;
    if (
      !(await confirmDialog({
        title: tr("断开账号"),
        message: tr("断开这个账号？机器人将无法再调用它。"),
        confirmText: tr("断开"),
        danger: true,
      }))
    )
      return;
    setDisconnecting(String(a.id));
    try {
      await api("/api/oauth/accounts/" + a.id, { method: "DELETE" });
      toast(tr("已断开"));
      await load();
    } catch (e) {
      toast(tr("操作失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setDisconnecting("");
    }
  }

  return (
    <>
      <div className="panel">
        <div className="panel-head">
          <h2>{tr("OAuth 连接器")}</h2>
          <span className="muted">{tr("{n} 个已配置", { n: fmtNum(providers.length) })}</span>
        </div>
        <p className="panel-sub">
          {tr("连接后机器人可通过 connector_list / connector_request 调用 Gmail、Google Calendar、GitHub、Slack、Notion 等外部服务；令牌加密存储并自动刷新。")}</p>
        {loading ? (
          <div className="loading">{tr("加载中…")}</div>
        ) : providers.length ? (
          <div className="cards" style={{ marginBottom: 0 }}>
            {providers.map((p) => (
              <div className="card" key={p.name}>
                <div className="k">{p.name}</div>
                <div style={{ margin: "8px 0", display: "flex", gap: 6, flexWrap: "wrap" }}>
                  {p.accounts && p.accounts.length ? (
                    p.accounts.map((x) => (
                      <span key={x} className="badge ok">
                        {x}
                      </span>
                    ))
                  ) : (
                    <span className="muted">{tr("未连接")}</span>
                  )}
                </div>
                <a className="btn sm" href={p.start_url}>
                  {tr("连接账号")}</a>
              </div>
            ))}
          </div>
        ) : (
          <div className="empty">
            {tr("服务端未配置连接器（在 config.json 的 connectors 中配置 client_id / client_secret）")}</div>
        )}
      </div>

      <div className="panel">
        <div className="panel-head">
          <h2>{tr("已连接账号")}</h2>
        </div>
        {accounts.length ? (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>{tr("服务")}</th>
                  <th>{tr("账号")}</th>
                  <th>{tr("权限")}</th>
                  <th>{tr("令牌过期")}</th>
                  <th>{tr("操作")}</th>
                </tr>
              </thead>
              <tbody>
                {accounts.map((a) => (
                  <tr key={a.id}>
                    <td>{a.provider}</td>
                    <td>{a.account}</td>
                    <td className="mono">{a.scopes || ""}</td>
                    <td className="nowrap">{a.expires_at ? fmtTime(a.expires_at) : "—"}</td>
                    <td>
                      <button
                        type="button"
                        className="btn danger sm"
                        disabled={disconnecting === String(a.id)}
                        onClick={() => void disconnect(a)}
                      >
                        {disconnecting === String(a.id) ? tr("处理中…") : tr("断开")}</button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <div className="empty">{tr("还没有连接任何账号")}</div>
        )}
      </div>
    </>
  );
}
