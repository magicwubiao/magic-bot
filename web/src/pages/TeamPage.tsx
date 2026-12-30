import { useCallback, useEffect, useState } from "react";
import { api, errMsg } from "../api";
import { useApp } from "../context";
import { fmtNum, fmtTime, fmtUSD } from "../utils";
import { confirmDialog } from "../components/Dialog";

interface Plan {
  id: string;
  name?: string;
  price_cents?: number;
  monthly_tokens?: number;
  max_seats?: number;
  features?: string[];
}

interface Subscription {
  plan?: string;
  monthly_tokens?: number;
  used_tokens?: number;
}

interface Team {
  name: string;
  plan?: string;
}

interface Member {
  user_id: number;
  email?: string;
  name?: string;
  role?: string;
}

interface Order {
  id: number;
  user_id?: number;
  plan: string;
  amount_cents: number;
  status: string;
  created_at?: string;
  paid_at?: string;
}

interface Invite {
  id: number;
  email: string;
  role: string;
  expires_at?: string;
  created_at?: string;
  accepted_at?: string;
}

export function TeamPage() {
  const { toast, isAdmin, navigate } = useApp();
  const [plans, setPlans] = useState<Plan[]>([]);
  const [sub, setSub] = useState<Subscription>({});
  const [team, setTeam] = useState<Team | null>(null);
  const [members, setMembers] = useState<Member[]>([]);
  const [loading, setLoading] = useState(true);

  const [tmName, setTmName] = useState("");
  const [tmPlan, setTmPlan] = useState("");
  const [tmEmail, setTmEmail] = useState("");
  const [tmRole, setTmRole] = useState("member");

  const [orders, setOrders] = useState<Order[]>([]);
  const [invites, setInvites] = useState<Invite[]>([]);
  const [invEmail, setInvEmail] = useState("");
  const [invRole, setInvRole] = useState("member");
  const [inviteUrl, setInviteUrl] = useState("");
  const [inviteToken, setInviteToken] = useState("");
  const [accepting, setAccepting] = useState(false);

  useEffect(() => {
    const m = /accept-invite\?token=([A-Za-z0-9_-]+)/.exec(window.location.hash || "");
    if (m) setInviteToken(m[1]);
  }, []);

  const load = useCallback(async () => {
    try {
      const [t, p, s, o, inv] = await Promise.all([
        api<{ team?: Team | null; members?: Member[] }>("/api/team").catch(() => ({
          team: null,
          members: [],
        })),
        api<{ plans?: Plan[] }>("/api/billing/plans").catch(() => ({ plans: [] })),
        api<Subscription>("/api/billing/subscription").catch(() => ({
          plan: "",
          monthly_tokens: 0,
          used_tokens: 0,
        })),
        api<{ orders?: Order[] }>("/api/billing/orders").catch(() => ({ orders: [] })),
        api<{ invites?: Invite[] }>("/api/team/invites").catch(() => ({ invites: [] })),
      ]);
      setTeam(t.team || null);
      setMembers(t.members || []);
      setPlans(p.plans || []);
      setSub(s || {});
      setOrders(o.orders || []);
      setInvites(inv.invites || []);
      setTmPlan((prev) => prev || (p.plans && p.plans[0] ? p.plans[0].id : ""));
    } catch (e) {
      toast("加载失败：" + errMsg(e), true);
    } finally {
      setLoading(false);
    }
  }, [toast]);

  useEffect(() => {
    void load();
  }, [load]);

  async function switchPlan(plan: string) {
    if (
      !(await confirmDialog({
        title: "切换套餐",
        message: "切换到套餐 " + plan + "？付费套餐将创建待支付订单，由管理员确认后生效。",
        confirmText: "切换",
      }))
    )
      return;
    try {
      const res = await api<{ plan?: string; order?: Order | null }>("/api/billing/orders", {
        method: "POST",
        body: { plan },
      });
      if (res && res.order) {
        toast("已创建订单 #" + res.order.id + "，等待支付/管理员确认");
      } else {
        toast("套餐已切换");
      }
      await load();
    } catch (e) {
      toast("切换失败：" + errMsg(e), true);
    }
  }

  async function confirmOrder(o: Order) {
    if (
      !(await confirmDialog({
        title: "确认订单",
        message: "确认订单 #" + o.id + " 已收款并生效套餐 " + o.plan + "？",
        confirmText: "确认收款",
      }))
    )
      return;
    try {
      await api("/api/billing/orders/" + o.id + "/confirm", { method: "POST", body: {} });
      toast("订单已确认，套餐已生效");
      await load();
    } catch (e) {
      toast("确认失败：" + errMsg(e), true);
    }
  }

  async function cancelOrder(o: Order) {
    if (
      !(await confirmDialog({
        title: "取消订单",
        message: "取消订单 #" + o.id + "？",
        confirmText: "取消订单",
        cancelText: "保留",
        danger: true,
      }))
    )
      return;
    try {
      await api("/api/billing/orders/" + o.id, { method: "DELETE" });
      toast("订单已取消");
      await load();
    } catch (e) {
      toast("取消失败：" + errMsg(e), true);
    }
  }

  async function createInvite() {
    if (!invEmail.trim()) {
      toast("请输入被邀请人邮箱", true);
      return;
    }
    try {
      const res = await api<{ invite?: Invite; invite_url?: string; email_sent?: boolean }>(
        "/api/team/invites",
        { method: "POST", body: { email: invEmail.trim(), role: invRole } },
      );
      setInvEmail("");
      setInviteUrl(res.invite_url || "");
      toast(res.email_sent ? "邀请邮件已发送" : "邀请已创建，请复制邀请链接发送给对方");
      await load();
    } catch (e) {
      toast("创建邀请失败：" + errMsg(e), true);
    }
  }

  async function revokeInvite(inv: Invite) {
    if (
      !(await confirmDialog({
        title: "撤销邀请",
        message: "撤销发给 " + inv.email + " 的邀请？",
        confirmText: "撤销",
        danger: true,
      }))
    )
      return;
    try {
      await api("/api/team/invites/" + inv.id, { method: "DELETE" });
      toast("邀请已撤销");
      await load();
    } catch (e) {
      toast("撤销失败：" + errMsg(e), true);
    }
  }

  async function acceptInvite() {
    if (!inviteToken) return;
    setAccepting(true);
    try {
      await api("/api/team/invites/accept", { method: "POST", body: { token: inviteToken } });
      toast("已加入团队");
      setInviteToken("");
      try {
        window.history.replaceState(null, "", "#team");
      } catch {
        /* ignore */
      }
      navigate("team");
      await load();
    } catch (e) {
      toast("接受邀请失败：" + errMsg(e), true);
    } finally {
      setAccepting(false);
    }
  }

  async function createTeam() {
    try {
      await api("/api/team", {
        method: "POST",
        body: { name: tmName.trim(), plan: tmPlan },
      });
      setTmName("");
      toast("团队已创建");
      await load();
    } catch (e) {
      toast("创建失败：" + errMsg(e), true);
    }
  }

  async function addMember() {
    try {
      await api("/api/team/members", {
        method: "POST",
        body: { email: tmEmail.trim(), role: tmRole },
      });
      setTmEmail("");
      toast("成员已添加");
      await load();
    } catch (e) {
      toast("添加失败：" + errMsg(e), true);
    }
  }

  async function removeMember(m: Member) {
    if (
      !(await confirmDialog({
        title: "移出成员",
        message: "将该成员移出团队？",
        confirmText: "移出",
        danger: true,
      }))
    )
      return;
    try {
      await api("/api/team/members/" + m.user_id, { method: "DELETE" });
      toast("已移除");
      await load();
    } catch (e) {
      toast("移除失败：" + errMsg(e), true);
    }
  }

  if (loading) return <div className="loading">加载中…</div>;

  const cur = sub.plan || "free";
  const quota = Number(sub.monthly_tokens || 0);
  const used = Number(sub.used_tokens || 0);
  const pct = quota > 0 ? Math.min(100, Math.round((used / quota) * 100)) : 0;

  return (
    <>
      {inviteToken ? (
        <div className="panel" style={{ marginBottom: 16 }}>
          <div className="panel-head">
            <h2>团队邀请</h2>
          </div>
          <p className="panel-sub">你收到了一份团队邀请，接受后将加入对方团队并共享团队套餐。</p>
          <button type="button" className="btn" disabled={accepting} onClick={() => void acceptInvite()}>
            {accepting ? "处理中…" : "接受团队邀请"}
          </button>
        </div>
      ) : null}
      <div className="panel">
        <div className="panel-head">
          <h2>订阅与套餐</h2>
          <span className="muted">当前：{cur}</span>
        </div>
        <div className="cards" style={{ marginBottom: 10 }}>
          <div className="card">
            <div className="k">当前套餐</div>
            <div className="v">{cur}</div>
            <div className="sub">自选套餐（支付由外部完成）</div>
          </div>
          <div className="card">
            <div className="k">本月已用 Tokens</div>
            <div className="v">{fmtNum(used)}</div>
            <div className="sub">
              配额 {quota > 0 ? `${fmtNum(quota)}（${pct}%）` : "不限"}
            </div>
            <div className="progress">
              <i style={{ width: pct + "%" }} />
            </div>
          </div>
        </div>
        {plans.length ? (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>套餐</th>
                  <th>价格</th>
                  <th>月度 Tokens</th>
                  <th>席位数</th>
                  <th>特性</th>
                  <th></th>
                </tr>
              </thead>
              <tbody>
                {plans.map((p) => {
                  const active = (p.id || "").toLowerCase() === String(cur).toLowerCase();
                  return (
                    <tr key={p.id}>
                      <td>
                        <strong>{p.name || p.id}</strong>{" "}
                        {active ? <span className="badge ok">当前套餐</span> : null}
                      </td>
                      <td>{fmtUSD((p.price_cents || 0) / 100)}/月</td>
                      <td>{p.monthly_tokens ? fmtNum(p.monthly_tokens) : "不限"}</td>
                      <td>{p.max_seats ? `${fmtNum(p.max_seats)} 人` : "—"}</td>
                      <td>{(p.features || []).join("、") || "—"}</td>
                      <td>
                        <button
                          type="button"
                          className="btn ghost sm"
                          disabled={active}
                          onClick={() => void switchPlan(p.id)}
                        >
                          切换
                        </button>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        ) : (
          <div className="empty">服务端未配置套餐（config.json 的 billing.plans）</div>
        )}
      </div>

      <div className="panel" style={{ marginTop: 16 }}>
        <div className="panel-head">
          <h2>计费订单</h2>
          <span className="muted">{fmtNum(orders.length)} 笔</span>
        </div>
        {orders.length ? (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>订单</th>
                  <th>套餐</th>
                  <th>金额</th>
                  <th>状态</th>
                  <th>创建时间</th>
                  <th>操作</th>
                </tr>
              </thead>
              <tbody>
                {orders.map((o) => (
                  <tr key={o.id}>
                    <td className="mono">#{o.id}</td>
                    <td>{o.plan}</td>
                    <td>{fmtUSD((o.amount_cents || 0) / 100)}</td>
                    <td>
                      <span className={"badge " + (o.status === "paid" ? "ok" : o.status === "pending" ? "accent" : "")}>
                        {o.status}
                      </span>
                    </td>
                    <td>{fmtTime(o.created_at)}</td>
                    <td className="nowrap">
                      {o.status === "pending" ? (
                        <>
                          <button type="button" className="btn ghost sm" onClick={() => void cancelOrder(o)}>
                            取消
                          </button>
                          {isAdmin ? (
                            <>
                              {" "}
                              <button type="button" className="btn sm" onClick={() => void confirmOrder(o)}>
                                确认收款
                              </button>
                            </>
                          ) : null}
                        </>
                      ) : (
                        <span className="muted">—</span>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <div className="empty">还没有订单</div>
        )}
      </div>

      {team ? (
        <div className="panel" style={{ marginTop: 16 }}>
          <div className="panel-head">
            <h2>团队：{team.name}</h2>
            <span className="badge accent">{team.plan || "free"}</span>
          </div>
          <p className="panel-sub">
            团队成员共享团队套餐的月度 Token 池；拥有者可添加/移除成员（受套餐席位上限约束）。
          </p>
          <div className="inline-form">
            <div className="field">
              <label>成员邮箱</label>
              <input
                type="email"
                placeholder="member@example.com"
                value={tmEmail}
                onChange={(e) => setTmEmail(e.target.value)}
              />
            </div>
            <div className="field small">
              <label>角色</label>
              <select value={tmRole} onChange={(e) => setTmRole(e.target.value)}>
                <option value="member">member</option>
                <option value="admin">admin</option>
              </select>
            </div>
            <button type="button" className="btn" onClick={() => void addMember()}>
              添加成员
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
                  <th>操作</th>
                </tr>
              </thead>
              <tbody>
                {members.map((m) => (
                  <tr key={m.user_id}>
                    <td>{fmtNum(m.user_id)}</td>
                    <td>{m.email || ""}</td>
                    <td>{m.name || "—"}</td>
                    <td>
                      <span className="badge">{m.role || "member"}</span>
                    </td>
                    <td>
                      {m.role === "owner" ? (
                        <span className="muted">拥有者不可移除</span>
                      ) : (
                        <button
                          type="button"
                          className="btn danger sm"
                          onClick={() => void removeMember(m)}
                        >
                          移除
                        </button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <div className="panel-head" style={{ marginTop: 18 }}>
            <h2>成员邀请</h2>
            <span className="muted">{fmtNum(invites.filter((i) => !i.accepted_at).length)} 个待接受</span>
          </div>
          <p className="panel-sub">邀请链接 7 天内有效；对方登录后用被邀请的邮箱打开链接即可加入团队。</p>
          <div className="inline-form">
            <div className="field">
              <label>被邀请人邮箱</label>
              <input
                type="email"
                placeholder="newmember@example.com"
                value={invEmail}
                onChange={(e) => setInvEmail(e.target.value)}
              />
            </div>
            <div className="field small">
              <label>角色</label>
              <select value={invRole} onChange={(e) => setInvRole(e.target.value)}>
                <option value="member">member</option>
                <option value="admin">admin</option>
              </select>
            </div>
            <button type="button" className="btn" onClick={() => void createInvite()}>
              创建邀请
            </button>
          </div>
          {inviteUrl ? (
            <div className="field">
              <label>邀请链接（请复制发送给对方）</label>
              <input readOnly value={inviteUrl} className="mono" onFocus={(e) => e.currentTarget.select()} />
            </div>
          ) : null}
          {invites.length ? (
            <div className="table-wrap">
              <table>
                <thead>
                  <tr>
                    <th>邮箱</th>
                    <th>角色</th>
                    <th>状态</th>
                    <th>过期时间</th>
                    <th>操作</th>
                  </tr>
                </thead>
                <tbody>
                  {invites.map((inv) => (
                    <tr key={inv.id}>
                      <td>{inv.email}</td>
                      <td>
                        <span className="badge">{inv.role}</span>
                      </td>
                      <td>{inv.accepted_at ? <span className="badge ok">已接受</span> : <span className="badge accent">待接受</span>}</td>
                      <td>{fmtTime(inv.expires_at)}</td>
                      <td>
                        {inv.accepted_at ? (
                          <span className="muted">—</span>
                        ) : (
                          <button type="button" className="btn danger sm" onClick={() => void revokeInvite(inv)}>
                            撤销
                          </button>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : null}
        </div>
      ) : (
        <div className="panel" style={{ marginTop: 16 }}>
          <div className="panel-head">
            <h2>我的团队</h2>
          </div>
          <p className="panel-sub">还没有加入团队。创建一个团队即可与同事共享套餐与 Token 池。</p>
          <div className="inline-form">
            <div className="field">
              <label>团队名称</label>
              <input
                placeholder="Acme 团队"
                value={tmName}
                onChange={(e) => setTmName(e.target.value)}
              />
            </div>
            <div className="field small">
              <label>套餐</label>
              <select value={tmPlan} onChange={(e) => setTmPlan(e.target.value)}>
                {plans.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name || p.id}
                  </option>
                ))}
              </select>
            </div>
            <button type="button" className="btn" onClick={() => void createTeam()}>
              创建团队
            </button>
          </div>
        </div>
      )}
    </>
  );
}
