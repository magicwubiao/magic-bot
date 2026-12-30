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

  const load = useCallback(async () => {
    try {
      const [u, a, s] = await Promise.all([
        api<{ users?: UserRow[] }>("/api/admin/users"),
        api<{ entries?: AuditEntry[] }>("/api/admin/audit?limit=100"),
        api<Stats>("/api/stats").catch(() => null),
      ]);
      setUsers((u && u.users) || []);
      setAudit((a && a.entries) || []);
      setStats(s);
    } catch (e) {
      toast("加载失败：" + errMsg(e), true);
    } finally {
      setLoading(false);
    }
  }, [toast]);

  useEffect(() => {
    void load();
  }, [load]);

  async function createUser() {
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
      toast("用户已创建");
      await load();
    } catch (e) {
      toast("创建失败：" + errMsg(e), true);
    }
  }

  async function patchUser(id: number, body: Record<string, unknown>) {
    try {
      await api("/api/admin/users/" + id, { method: "PATCH", body });
      toast("已保存");
      await load();
    } catch (e) {
      toast("操作失败：" + errMsg(e), true);
    }
  }

  if (loading) return <div className="loading">加载中…</div>;

  return (
    <>
      <div className="panel">
        <div className="panel-head">
          <h2>用户管理</h2>
          <span className="muted">{fmtNum(users.length)} 个账户</span>
        </div>
        <div className="inline-form">
          <div className="field">
            <label>邮箱</label>
            <input
              type="email"
              placeholder="user@example.com"
              value={email}
              onChange={(e) => setEmail(e.target.value)}
            />
          </div>
          <div className="field">
            <label>名称</label>
            <input
              maxLength={80}
              placeholder="可选"
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </div>
          <div className="field">
            <label>初始密码</label>
            <input
              type="password"
              placeholder="≥ 8 位"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
            />
          </div>
          <div className="field small">
            <label>角色</label>
            <select value={role} onChange={(e) => setRole(e.target.value)}>
              <option value="user">普通用户</option>
              <option value="admin">管理员</option>
            </select>
          </div>
          <div className="field small">
            <label>月度 Token 配额</label>
            <input
              type="number"
              min={0}
              value={quota}
              onChange={(e) => setQuota(e.target.value)}
            />
          </div>
          <button type="button" className="btn" onClick={() => void createUser()}>
            创建用户
          </button>
        </div>
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th>ID</th>
                <th>邮箱</th>
                <th>名称</th>
                <th>角色</th>
                <th>状态</th>
                <th>月度配额</th>
                <th>创建时间</th>
                <th>操作</th>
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
                      {isSelf ? <span className="badge accent" style={{ marginLeft: 4 }}>我</span> : null}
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
                        <span className="muted">不限</span>
                      )}
                    </td>
                    <td className="nowrap">{fmtTime(u.created_at)}</td>
                    <td className="nowrap">
                      <button
                        type="button"
                        className="btn ghost sm"
                        onClick={async () => {
                          const next = u.role === "admin" ? "user" : "admin";
                          if (
                            await confirmDialog({
                              title: "修改角色",
                              message: "将该用户角色改为 " + next + "？",
                              confirmText: "确认修改",
                              danger: next === "user",
                            })
                          ) {
                            void patchUser(u.id, { role: next });
                          }
                        }}
                      >
                        {u.role === "admin" ? "降为用户" : "设为管理员"}
                      </button>{" "}
                      <button
                        type="button"
                        className="btn ghost sm"
                        onClick={async () => {
                          const next = u.status === "active" ? "disabled" : "active";
                          if (
                            await confirmDialog({
                              title: next === "disabled" ? "禁用用户" : "启用用户",
                              message: (next === "disabled" ? "禁用" : "启用") + "该用户？",
                              confirmText: next === "disabled" ? "禁用" : "启用",
                              danger: next === "disabled",
                            })
                          ) {
                            void patchUser(u.id, { status: next });
                          }
                        }}
                      >
                        {u.status === "active" ? "禁用" : "启用"}
                      </button>{" "}
                      <button
                        type="button"
                        className="btn ghost sm"
                        onClick={async () => {
                          const raw = await promptDialog({
                            title: "设置月度 Token 配额",
                            message: "月度 Token 配额（0 表示不限）：",
                            label: "配额",
                            defaultValue: String(u.monthly_token_quota || 0),
                            inputType: "number",
                            confirmText: "保存",
                          });
                          if (raw === null) return;
                          const n = Number(raw);
                          if (!isFinite(n) || n < 0) {
                            toast("请输入非负整数", true);
                            return;
                          }
                          void patchUser(u.id, { monthly_token_quota: Math.floor(n) });
                        }}
                      >
                        配额
                      </button>{" "}
                      <button
                        type="button"
                        className="btn ghost sm"
                        onClick={async () => {
                          const pw = await promptDialog({
                            title: "重置用户密码",
                            message: "输入新密码（至少 8 位）：",
                            label: "新密码",
                            inputType: "password",
                            confirmText: "重置密码",
                            required: true,
                          });
                          if (!pw) return;
                          if (pw.length < 8) {
                            toast("密码至少 8 位", true);
                            return;
                          }
                          void patchUser(u.id, { password: pw });
                        }}
                      >
                        改密
                      </button>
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
          <h2>审计日志</h2>
          <span className="muted">最近 {fmtNum(audit.length)} 条</span>
        </div>
        {audit.length ? (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>时间</th>
                  <th>操作者</th>
                  <th>动作</th>
                  <th>对象</th>
                  <th>详情</th>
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
          <div className="empty">暂无审计记录</div>
        )}
      </div>

      <div className="panel">
        <div className="panel-head">
          <h2>运行指标</h2>
          {stats ? (
            <span className="muted">
              v{stats.version || ""} · 运行 {fmtNum(Math.round((stats.uptime_seconds || 0) / 60))} 分钟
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
                  <th>内存分配</th>
                  <td>{fmtBytes(stats.memory_alloc_bytes)}</td>
                </tr>
                <tr>
                  <th>内存总量</th>
                  <td>{fmtBytes(stats.memory_sys_bytes)}</td>
                </tr>
                <tr>
                  <th>机器人数量</th>
                  <td>{fmtNum(stats.bots)}</td>
                </tr>
              </tbody>
            </table>
            <pre className="code">{JSON.stringify(stats.metrics || {}, null, 2)}</pre>
          </div>
        ) : (
          <div className="empty">无法获取运行指标</div>
        )}
      </div>
    </>
  );
}
