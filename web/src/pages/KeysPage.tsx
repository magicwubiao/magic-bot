import { useCallback, useEffect, useState } from "react";
import { api, errMsg } from "../api";
import { useApp } from "../context";
import { fmtNum, fmtTime } from "../utils";
import { confirmDialog } from "../components/Dialog";

interface APIKey {
  id: string | number;
  name?: string;
  prefix: string;
  rpm_limit?: number;
  monthly_token_limit?: number;
  enabled: boolean;
  revoked_at?: string;
  last_used_at?: string;
  created_at?: string;
  api_key?: string;
}

export function KeysPage() {
  const { toast, user } = useApp();
  const canCreate = !!(user && user.id > 0);
  const [keys, setKeys] = useState<APIKey[]>([]);
  const [reveal, setReveal] = useState<string>("");
  const [name, setName] = useState("");
  const [rpm, setRpm] = useState("0");
  const [monthly, setMonthly] = useState("0");
  const [loading, setLoading] = useState(true);

  const load = useCallback(async () => {
    try {
      const data = await api<{ keys?: APIKey[] }>("/api/keys");
      setKeys(data.keys || []);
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
    try {
      const data = await api<APIKey>("/api/keys", {
        method: "POST",
        body: {
          name: name.trim() || "default",
          rpm_limit: Number(rpm || 0),
          monthly_token_limit: Number(monthly || 0),
        },
      });
      setReveal(data.api_key || "");
      setName("");
      setRpm("0");
      setMonthly("0");
      toast("API Key 已创建");
      await load();
    } catch (e) {
      toast("创建失败：" + errMsg(e), true);
    }
  }

  async function revoke(k: APIKey) {
    if (
      !(await confirmDialog({
        title: "撤销 API Key",
        message: "撤销后该 Key 立即失效，确定继续？",
        confirmText: "撤销",
        danger: true,
      }))
    )
      return;
    try {
      await api("/api/keys/" + k.id, { method: "DELETE" });
      toast("已撤销");
      await load();
    } catch (e) {
      toast("撤销失败：" + errMsg(e), true);
    }
  }

  async function copyReveal() {
    try {
      await navigator.clipboard.writeText(reveal);
      toast("已复制到剪贴板");
    } catch {
      toast("复制失败，请手动选择文本复制", true);
    }
  }

  return (
    <>
      <div className="panel">
        <div className="panel-head">
          <h2>创建 API Key</h2>
        </div>
        <div className="panel-sub">
          用于以你的身份调用 <span className="mono">/api/*</span> 与 OpenAI 兼容的{" "}
          <span className="mono">/v1/*</span>{" "}
          接口。可设置每分钟请求数（RPM）与每月 Token 上限，0 表示不限制。
        </div>
        {!canCreate ? (
          <div className="note">当前为无用户账户的会话，无法创建持久化 API Key。请使用邮箱注册/登录后创建。</div>
        ) : null}
        {reveal ? (
          <>
            <div className="copy-box">
              <code>{reveal}</code>
              <button type="button" className="btn sm" onClick={() => void copyReveal()}>
                复制
              </button>
              <button type="button" className="btn ghost sm" onClick={() => setReveal("")}>
                我已保存
              </button>
            </div>
            <div className="note">API Key 仅在此处显示一次，请立即复制保存。丢失后只能重新生成。</div>
          </>
        ) : null}
        <div className="inline-form">
          <div className="field">
            <label>名称</label>
            <input
              value={name}
              onChange={(e) => setName(e.target.value)}
              maxLength={80}
              placeholder="如 ci / staging"
            />
          </div>
          <div className="field small">
            <label>RPM 限制</label>
            <input type="number" min={0} value={rpm} onChange={(e) => setRpm(e.target.value)} />
          </div>
          <div className="field small">
            <label>月度 Token 上限</label>
            <input type="number" min={0} value={monthly} onChange={(e) => setMonthly(e.target.value)} />
          </div>
          <button type="button" className="btn" disabled={!canCreate} onClick={() => void create()}>
            生成 Key
          </button>
        </div>
      </div>

      <div className="panel">
        <div className="panel-head">
          <h2>我的 API Keys</h2>
          <span className="muted">{fmtNum(keys.length)} 个</span>
        </div>
        {loading ? (
          <div className="loading">加载中…</div>
        ) : keys.length ? (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>名称</th>
                  <th>前缀</th>
                  <th>RPM</th>
                  <th>月度 Token 上限</th>
                  <th>状态</th>
                  <th>最近使用</th>
                  <th>创建时间</th>
                  <th></th>
                </tr>
              </thead>
              <tbody>
                {keys.map((k) => {
                  const enabled = k.enabled && !k.revoked_at;
                  return (
                    <tr key={k.id}>
                      <td>
                        <strong>{k.name || "default"}</strong>
                      </td>
                      <td className="mono">{k.prefix}…</td>
                      <td>
                        {k.rpm_limit ? fmtNum(k.rpm_limit) : <span className="muted">不限</span>}
                      </td>
                      <td>
                        {k.monthly_token_limit ? (
                          fmtNum(k.monthly_token_limit)
                        ) : (
                          <span className="muted">不限</span>
                        )}
                      </td>
                      <td>
                        {enabled ? (
                          <span className="badge ok">启用</span>
                        ) : (
                          <span className="badge danger">已撤销</span>
                        )}
                      </td>
                      <td className="nowrap">
                        {k.last_used_at ? fmtTime(k.last_used_at) : <span className="muted">从未</span>}
                      </td>
                      <td className="nowrap">{fmtTime(k.created_at)}</td>
                      <td>
                        {enabled ? (
                          <button
                            type="button"
                            className="btn danger sm"
                            onClick={() => void revoke(k)}
                          >
                            撤销
                          </button>
                        ) : null}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        ) : (
          <div className="empty">还没有 API Key</div>
        )}
      </div>
    </>
  );
}
