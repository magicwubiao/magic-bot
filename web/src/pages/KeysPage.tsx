import { t as tr } from "../i18n";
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
  const [creating, setCreating] = useState(false);
  const [revoking, setRevoking] = useState("");
  const [editingId, setEditingId] = useState<string | number | null>(null);
  const [editName, setEditName] = useState("");
  const [editRpm, setEditRpm] = useState("0");
  const [editMonthly, setEditMonthly] = useState("0");
  const [saving, setSaving] = useState(false);

  const load = useCallback(async () => {
    try {
      const data = await api<{ keys?: APIKey[] }>("/api/keys");
      setKeys(data.keys || []);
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
    if (creating) return;
    setCreating(true);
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
      toast(tr("API Key 已创建"));
      await load();
    } catch (e) {
      toast(tr("创建失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setCreating(false);
    }
  }

  function startEdit(k: APIKey) {
    setEditingId(k.id);
    setEditName(k.name || "default");
    setEditRpm(String(k.rpm_limit || 0));
    setEditMonthly(String(k.monthly_token_limit || 0));
    window.scrollTo({ top: 0, behavior: "smooth" });
  }

  function resetEdit() {
    setEditingId(null);
    setEditName("");
    setEditRpm("0");
    setEditMonthly("0");
  }

  async function saveEdit() {
    if (saving || editingId === null) return;
    if (!editName.trim()) {
      toast(tr("请填写名称"), true);
      return;
    }
    setSaving(true);
    try {
      await api("/api/keys/" + editingId, {
        method: "PATCH",
        body: {
          name: editName.trim(),
          rpm_limit: Number(editRpm || 0),
          monthly_token_limit: Number(editMonthly || 0),
        },
      });
      toast(tr("已保存"));
      resetEdit();
      await load();
    } catch (e) {
      toast(tr("保存失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setSaving(false);
    }
  }

  async function revoke(k: APIKey) {
    if (revoking) return;
    if (
      !(await confirmDialog({
        title: tr("撤销 API Key"),
        message: tr("撤销后该 Key 立即失效，确定继续？"),
        confirmText: tr("撤销"),
        danger: true,
      }))
    )
      return;
    setRevoking(String(k.id));
    try {
      await api("/api/keys/" + k.id, { method: "DELETE" });
      toast(tr("已撤销"));
      if (editingId === k.id) resetEdit();
      await load();
    } catch (e) {
      toast(tr("撤销失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setRevoking("");
    }
  }

  async function copyReveal() {
    try {
      await navigator.clipboard.writeText(reveal);
      toast(tr("已复制到剪贴板"));
    } catch {
      toast(tr("复制失败，请手动选择文本复制"), true);
    }
  }

  return (
    <>
      <div className="panel">
        <div className="panel-head">
          <h2>{tr("创建 API Key")}</h2>
        </div>
        <div className="panel-sub">
          {tr("用于以你的身份调用")} <span className="mono">/api/*</span> {tr("与 OpenAI 兼容的")}{" "}
          <span className="mono">/v1/*</span> {tr("接口。可设置每分钟请求数（RPM）与每月 Token 上限，0 表示不限制。")}</div>
        {!canCreate ? (
          <div className="note">{tr("当前为无用户账户的会话，无法创建持久化 API Key。请使用邮箱注册/登录后创建。")}</div>
        ) : null}
        {reveal ? (
          <>
            <div className="copy-box">
              <code>{reveal}</code>
              <button type="button" className="btn sm" onClick={() => void copyReveal()}>
                {tr("复制")}</button>
              <button type="button" className="btn ghost sm" onClick={() => setReveal("")}>
                {tr("我已保存")}</button>
            </div>
            <div className="note">{tr("API Key 仅在此处显示一次，请立即复制保存。丢失后只能重新生成。")}</div>
          </>
        ) : null}
        <div className="inline-form">
          <div className="field">
            <label>{tr("名称")}</label>
            <input
              value={name}
              onChange={(e) => setName(e.target.value)}
              maxLength={80}
              placeholder={tr("如 ci / staging")}
            />
          </div>
          <div className="field small">
            <label>{tr("RPM 限制")}</label>
            <input type="number" min={0} value={rpm} onChange={(e) => setRpm(e.target.value)} />
          </div>
          <div className="field small">
            <label>{tr("月度 Token 上限")}</label>
            <input type="number" min={0} value={monthly} onChange={(e) => setMonthly(e.target.value)} />
          </div>
          <button type="button" className="btn" disabled={!canCreate || creating} onClick={() => void create()}>
            {creating ? tr("创建中…") : tr("生成 Key")}</button>
        </div>
      </div>

      {editingId !== null ? (
        <div className="panel">
          <div className="panel-head">
            <h2>{tr("编辑 API Key")}</h2>
          </div>
          <div className="inline-form">
            <div className="field">
              <label>{tr("名称")}</label>
              <input
                value={editName}
                onChange={(e) => setEditName(e.target.value)}
                maxLength={80}
              />
            </div>
            <div className="field small">
              <label>{tr("RPM 限制")}</label>
              <input
                type="number"
                min={0}
                value={editRpm}
                onChange={(e) => setEditRpm(e.target.value)}
              />
            </div>
            <div className="field small">
              <label>{tr("月度 Token 上限")}</label>
              <input
                type="number"
                min={0}
                value={editMonthly}
                onChange={(e) => setEditMonthly(e.target.value)}
              />
            </div>
            <button type="button" className="btn" disabled={saving} onClick={() => void saveEdit()}>
              {saving ? tr("保存中…") : tr("保存修改")}
            </button>
            <button type="button" className="btn ghost" disabled={saving} onClick={resetEdit}>
              {tr("取消编辑")}
            </button>
          </div>
        </div>
      ) : null}

      <div className="panel">
        <div className="panel-head">
          <h2>{tr("我的 API Keys")}</h2>
          <span className="muted">{tr("{n} 个", { n: fmtNum(keys.length) })}</span>
        </div>
        {loading ? (
          <div className="loading">{tr("加载中…")}</div>
        ) : keys.length ? (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>{tr("名称")}</th>
                  <th>{tr("前缀")}</th>
                  <th>RPM</th>
                  <th>{tr("月度 Token 上限")}</th>
                  <th>{tr("状态")}</th>
                  <th>{tr("最近使用")}</th>
                  <th>{tr("创建时间")}</th>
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
                        {k.rpm_limit ? fmtNum(k.rpm_limit) : <span className="muted">{tr("不限")}</span>}
                      </td>
                      <td>
                        {k.monthly_token_limit ? (
                          fmtNum(k.monthly_token_limit)
                        ) : (
                          <span className="muted">{tr("不限")}</span>
                        )}
                      </td>
                      <td>
                        {enabled ? (
                          <span className="badge ok">{tr("启用")}</span>
                        ) : (
                          <span className="badge danger">{tr("已撤销")}</span>
                        )}
                      </td>
                      <td className="nowrap">
                        {k.last_used_at ? fmtTime(k.last_used_at) : <span className="muted">{tr("从未")}</span>}
                      </td>
                      <td className="nowrap">{fmtTime(k.created_at)}</td>
                      <td className="nowrap">
                        {enabled ? (
                          <>
                            <button
                              type="button"
                              className="btn ghost sm"
                              disabled={!!revoking}
                              onClick={() => startEdit(k)}
                            >
                              {tr("编辑")}</button>{" "}
                            <button
                              type="button"
                              className="btn danger sm"
                              disabled={revoking === String(k.id)}
                              onClick={() => void revoke(k)}
                            >
                              {revoking === String(k.id) ? tr("处理中…") : tr("撤销")}</button>
                          </>
                        ) : null}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        ) : (
          <div className="empty">{tr("还没有 API Key")}</div>
        )}
      </div>
    </>
  );
}
