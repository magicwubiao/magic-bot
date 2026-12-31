import { t as tr } from "../i18n";
import { useCallback, useEffect, useState } from "react";
import { api, errMsg } from "../api";
import { useApp } from "../context";
import { fmtBytes, fmtNum, fmtTime } from "../utils";
import { confirmDialog, promptDialog } from "../components/Dialog";

interface UserRow {
  id: number;
  email: string;
  name?: string;
  role: string;
  status: string;
  monthly_token_quota?: number;
  created_at?: string;
}

interface AuditEntry {
  created_at?: string;
  actor?: string;
  action: string;
  target?: string;
  detail?: string;
  ip?: string;
}

interface Stats {
  version?: string;
  uptime_seconds?: number;
  goroutines?: number;
  memory_alloc_bytes?: number;
  memory_sys_bytes?: number;
  bots?: number;
  metrics?: Record<string, unknown>;
}

export function AdminPage() {
  const { toast, user } = useApp();
  const [users, setUsers] = useState<UserRow[]>([]);
  const [audit, setAudit] = useState<AuditEntry[]>([]);
  const [stats, setStats] = useState<Stats | null>(null);
  const [loading, setLoading] = useState(true);

  const [email, setEmail] = useState("");
  const [name, setName] = useState("");
  const [password, setPassword] = useState("");
  const [role, setRole] = useState("user");
  const [quota, setQuota] = useState("0");
  const [creating, setCreating] = useState(false);
  const [busyUser, setBusyUser] = useState<number | null>(null);
  const [openRegistration, setOpenRegistration] = useState(false);
  const [savingSetting, setSavingSetting] = useState(false);

  const load = useCallback(async () => {
    try {
      const [u, a, s, st] = await Promise.all([
        api<{ users?: UserRow[] }>("/api/admin/users"),
        api<{ entries?: AuditEntry[] }>("/api/admin/audit?limit=100"),
        api<Stats>("/api/stats").catch(() => null),
        api<{ allow_registration?: boolean }>("/api/admin/settings").catch(() => null),
      ]);
      setUsers((u && u.users) || []);
      setAudit((a && a.entries) || []);
      setStats(s);
      if (st) setOpenRegistration(!!st.allow_registration);
    } catch (e) {
      toast(tr("加载失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setLoading(false);
    }
  }, [toast]);

  useEffect(() => {
    void load();
  }, [load]);

  async function createUser() {
    if (creating) return;
    setCreating(true);
    try {
      await api("/api/admin/users", {
        method: "POST",
        body: {
          email: email.trim(),
          name: name.trim(),
          password,
          role,
          monthly_token_quota: Number(quota || 0),
        },
      });
      setEmail("");
      setName("");
      setPassword("");
      setRole("user");
      setQuota("0");
      toast(tr("用户已创建"));
      await load();
    } catch (e) {
      toast(tr("创建失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setCreating(false);
    }
  }

  async function patchUser(id: number, body: Record<string, unknown>) {
    if (busyUser !== null) return;
    setBusyUser(id);
    try {
      await api("/api/admin/users/" + id, { method: "PATCH", body });
      toast(tr("已保存"));
      await load();
    } catch (e) {
      toast(tr("操作失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setBusyUser(null);
    }
  }

  async function toggleRegistration() {
    if (savingSetting) return;
    setSavingSetting(true);
    try {
      const next = !openRegistration;
      const res = await api<{ allow_registration?: boolean }>("/api/admin/settings", {
        method: "PATCH",
        body: { allow_registration: next },
      });
      setOpenRegistration(!!(res && res.allow_registration));
      toast(next ? tr("已开启普通用户自助注册") : tr("已关闭普通用户自助注册"));
      await load();
    } catch (e) {
      toast(tr("操作失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setSavingSetting(false);
    }
  }

  if (loading) return <div className="loading">{tr("加载中…")}</div>;

  return (
    <>
      <div className="panel">
        <div className="panel-head">
          <h2>{tr("用户管理")}</h2>
          <span className="muted">{tr("{n} 个账户", { n: fmtNum(users.length) })}</span>
        </div>
        <div className="inline-form" style={{ alignItems: "center", justifyContent: "space-between", marginBottom: 12 }}>
          <div>
            <strong>{tr("普通用户自助注册")}</strong>{" "}
            <span className={"badge" + (openRegistration ? " ok" : "")}>
              {openRegistration ? tr("已开启") : tr("已关闭")}
            </span>
            <div className="muted" style={{ marginTop: 4 }}>
              {tr("开启后，任何人都可在登录页注册普通用户账户；关闭时仅管理员可创建账户。")}
            </div>
          </div>
          <button type="button" className="btn sm" disabled={savingSetting} onClick={() => void toggleRegistration()}>
            {savingSetting ? tr("保存中…") : openRegistration ? tr("关闭自助注册") : tr("开启自助注册")}
          </button>
        </div>
        <div className="inline-form">
          <div className="field">
            <label>{tr("邮箱")}</label>
            <input
              type="email"
              placeholder="user@example.com"
              value={email}
              onChange={(e) => setEmail(e.target.value)}
            />
          </div>
          <div className="field">
            <label>{tr("名称")}</label>
            <input
              maxLength={80}
              placeholder={tr("可选")}
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </div>
          <div className="field">
            <label>{tr("初始密码")}</label>
            <input
              type="password"
              placeholder={tr("≥ 8 位")}
              value={password}
              onChange={(e) => setPassword(e.target.value)}
            />
          </div>
          <div className="field small">
            <label>{tr("角色")}</label>
            <select value={role} onChange={(e) => setRole(e.target.value)}>
              <option value="user">{tr("普通用户")}</option>
              <option value="admin">{tr("管理员")}</option>
            </select>
          </div>
          <div className="field small">
            <label>{tr("月度 Token 配额")}</label>
            <input
              type="number"
              min={0}
              value={quota}
              onChange={(e) => setQuota(e.target.value)}
            />
          </div>
          <button type="button" className="btn" disabled={creating} onClick={() => void createUser()}>
            {creating ? tr("创建中…") : tr("创建用户")}</button>
        </div>
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th>ID</th>
                <th>{tr("邮箱")}</th>
                <th>{tr("名称")}</th>
                <th>{tr("角色")}</th>
                <th>{tr("状态")}</th>
                <th>{tr("月度配额")}</th>
                <th>{tr("创建时间")}</th>
                <th>{tr("操作")}</th>
              </tr>
            </thead>
            <tbody>
              {users.map((u) => {
                const isSelf = !!user && user.id === u.id;
                return (
                  <tr key={u.id}>
                    <td>{u.id}</td>
                    <td>
                      {u.email}
                      {isSelf ? <span className="badge accent" style={{ marginLeft: 4 }}>{tr("我")}</span> : null}
                    </td>
                    <td>{u.name || "—"}</td>
                    <td>
                      {u.role === "admin" ? (
                        <span className="badge accent">admin</span>
                      ) : (
                        <span className="badge">user</span>
                      )}
                    </td>
                    <td>
                      {u.status === "active" ? (
                        <span className="badge ok">active</span>
                      ) : (
                        <span className="badge danger">disabled</span>
                      )}
                    </td>
                    <td>
                      {u.monthly_token_quota && u.monthly_token_quota > 0 ? (
                        fmtNum(u.monthly_token_quota)
                      ) : (
                        <span className="muted">{tr("不限")}</span>
                      )}
                    </td>
                    <td className="nowrap">{fmtTime(u.created_at)}</td>
                    <td className="nowrap">
                      <button
                        type="button"
                        className="btn ghost sm"
                        disabled={busyUser === u.id}
                        onClick={async () => {
                          const next = u.role === "admin" ? "user" : "admin";
                          if (
                            await confirmDialog({
                              title: tr("修改角色"),
                              message: tr("将该用户角色改为 {next}？", { next: next }),
                              confirmText: tr("确认修改"),
                              danger: next === "user",
                            })
                          ) {
                            void patchUser(u.id, { role: next });
                          }
                        }}
                      >
                        {u.role === "admin" ? tr("降为用户") : tr("设为管理员")}
                      </button>{" "}
                      <button
                        type="button"
                        className="btn ghost sm"
                        disabled={busyUser === u.id}
                        onClick={async () => {
                          const next = u.status === "active" ? "disabled" : "active";
                          if (
                            await confirmDialog({
                              title: next === "disabled" ? tr("禁用用户") : tr("启用用户"),
                              message: next === "disabled" ? tr("禁用该用户？") : tr("启用该用户？"),
                              confirmText: next === "disabled" ? tr("禁用") : tr("启用"),
                              danger: next === "disabled",
                            })
                          ) {
                            void patchUser(u.id, { status: next });
                          }
                        }}
                      >
                        {u.status === "active" ? tr("禁用") : tr("启用")}
                      </button>{" "}
                      <button
                        type="button"
                        className="btn ghost sm"
                        disabled={busyUser === u.id}
                        onClick={async () => {
                          const raw = await promptDialog({
                            title: tr("设置月度 Token 配额"),
                            message: tr("月度 Token 配额（0 表示不限）："),
                            label: tr("配额"),
                            defaultValue: String(u.monthly_token_quota || 0),
                            inputType: "number",
                            confirmText: tr("保存"),
                          });
                          if (raw === null) return;
                          const n = Number(raw);
                          if (!isFinite(n) || n < 0) {
                            toast(tr("请输入非负整数"), true);
                            return;
                          }
                          void patchUser(u.id, { monthly_token_quota: Math.floor(n) });
                        }}
                      >
                        {tr("配额")}</button>{" "}
                      <button
                        type="button"
                        className="btn ghost sm"
                        disabled={busyUser === u.id}
                        onClick={async () => {
                          const raw = await promptDialog({
                            title: tr("修改名称"),
                            message: tr("输入新的显示名称："),
                            label: tr("名称"),
                            defaultValue: u.name || "",
                            confirmText: tr("保存"),
                          });
                          if (raw === null) return;
                          const nm = raw.trim();
                          if (!nm || nm.length > 80) {
                            toast(tr("名称不能为空且不超过 80 个字符"), true);
                            return;
                          }
                          void patchUser(u.id, { name: nm });
                        }}
                      >
                        {tr("改名")}</button>{" "}
                      <button
                        type="button"
                        className="btn ghost sm"
                        disabled={busyUser === u.id}
                        onClick={async () => {
                          const pw = await promptDialog({
                            title: tr("重置用户密码"),
                            message: tr("输入新密码（至少 8 位）："),
                            label: tr("新密码"),
                            inputType: "password",
                            confirmText: tr("重置密码"),
                            required: true,
                          });
                          if (!pw) return;
                          if (pw.length < 8) {
                            toast(tr("密码至少 8 位"), true);
                            return;
                          }
                          void patchUser(u.id, { password: pw });
                        }}
                      >
                        {tr("改密")}</button>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      </div>

      <div className="panel">
        <div className="panel-head">
          <h2>{tr("审计日志")}</h2>
          <span className="muted">{tr("最近 {n} 条", { n: fmtNum(audit.length) })}</span>
        </div>
        {audit.length ? (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>{tr("时间")}</th>
                  <th>{tr("操作者")}</th>
                  <th>{tr("动作")}</th>
                  <th>{tr("对象")}</th>
                  <th>{tr("详情")}</th>
                  <th>IP</th>
                </tr>
              </thead>
              <tbody>
                {audit.map((a, i) => (
                  <tr key={i}>
                    <td className="nowrap">{fmtTime(a.created_at)}</td>
                    <td>{a.actor || "—"}</td>
                    <td>
                      <span className="badge">{a.action}</span>
                    </td>
                    <td className="mono">{a.target || "—"}</td>
                    <td>{a.detail || ""}</td>
                    <td className="mono">{a.ip || ""}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <div className="empty">{tr("暂无审计记录")}</div>
        )}
      </div>

      <div className="panel">
        <div className="panel-head">
          <h2>{tr("运行指标")}</h2>
          {stats ? (
            <span className="muted">
              {tr("v{version} · 运行 {n} 分钟", {
                version: stats.version || "",
                n: fmtNum(Math.round((stats.uptime_seconds || 0) / 60)),
              })}
            </span>
          ) : null}
        </div>
        {stats ? (
          <div className="two-col">
            <table>
              <tbody>
                <tr>
                  <th>Goroutines</th>
                  <td>{fmtNum(stats.goroutines)}</td>
                </tr>
                <tr>
                  <th>{tr("内存分配")}</th>
                  <td>{fmtBytes(stats.memory_alloc_bytes)}</td>
                </tr>
                <tr>
                  <th>{tr("内存总量")}</th>
                  <td>{fmtBytes(stats.memory_sys_bytes)}</td>
                </tr>
                <tr>
                  <th>{tr("机器人数量")}</th>
                  <td>{fmtNum(stats.bots)}</td>
                </tr>
              </tbody>
            </table>
            <pre className="code">{JSON.stringify(stats.metrics || {}, null, 2)}</pre>
          </div>
        ) : (
          <div className="empty">{tr("无法获取运行指标")}</div>
        )}
      </div>
    </>
  );
}
