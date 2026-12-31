import { t as tr } from "../i18n";
import { useCallback, useEffect, useState } from "react";
import { api, errMsg } from "../api";
import { useApp } from "../context";
import { fmtNum, fmtTime, fmtUSD, joinNames } from "../utils";
import { confirmDialog, promptDialog } from "../components/Dialog";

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
  id?: number;
  name: string;
  plan?: string;
  owner_id?: number;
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

interface Invoice {
  id: number;
  number: string;
  order_id?: number;
  user_id?: number;
  plan: string;
  amount_cents: number;
  currency?: string;
  provider?: string;
  status: string;
  created_at?: string;
  refunded_at?: string;
}

export function TeamPage() {
  const { toast, isAdmin, navigate, user } = useApp();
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
  const [invoices, setInvoices] = useState<Invoice[]>([]);
  const [invites, setInvites] = useState<Invite[]>([]);
  const [invEmail, setInvEmail] = useState("");
  const [invRole, setInvRole] = useState("member");
  const [inviteUrl, setInviteUrl] = useState("");
  const [inviteToken, setInviteToken] = useState("");
  const [accepting, setAccepting] = useState(false);
  const [pending, setPending] = useState("");

  useEffect(() => {
    const m = /accept-invite\?token=([A-Za-z0-9_-]+)/.exec(window.location.hash || "");
    if (m) setInviteToken(m[1]);
  }, []);

  const load = useCallback(async () => {
    try {
      const [t, p, s, o, inv, invc] = await Promise.all([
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
        api<{ invoices?: Invoice[] }>("/api/billing/invoices?limit=100" + (isAdmin ? "&all=1" : "")).catch(
          () => ({ invoices: [] }),
        ),
      ]);
      setTeam(t.team || null);
      setMembers(t.members || []);
      setPlans(p.plans || []);
      setSub(s || {});
      setOrders(o.orders || []);
      setInvites(inv.invites || []);
      setInvoices(invc.invoices || []);
      setTmPlan((prev) => prev || (p.plans && p.plans[0] ? p.plans[0].id : ""));
    } catch (e) {
      toast(tr("加载失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setLoading(false);
    }
  }, [toast, isAdmin]);

  useEffect(() => {
    void load();
  }, [load]);

  async function switchPlan(plan: string) {
    if (pending) return;
    if (
      !(await confirmDialog({
        title: tr("切换套餐"),
        message: tr("切换到套餐 {plan}？付费套餐将创建待支付订单，由管理员确认后生效。", { plan: plan }),
        confirmText: tr("切换"),
      }))
    )
      return;
    setPending("plan:" + plan);
    try {
      const res = await api<{ plan?: string; order?: Order | null }>("/api/billing/orders", {
        method: "POST",
        body: { plan },
      });
      if (res && res.order) {
        toast(tr("已创建订单 #{id}，等待支付/管理员确认", { id: res.order.id }));
      } else {
        toast(tr("套餐已切换"));
      }
      await load();
    } catch (e) {
      toast(tr("切换失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setPending("");
    }
  }

  async function confirmOrder(o: Order) {
    if (pending) return;
    if (
      !(await confirmDialog({
        title: tr("确认订单"),
        message: tr("确认订单 #{id} 已收款并生效套餐 {plan}？", { id: o.id, plan: o.plan }),
        confirmText: tr("确认收款"),
      }))
    )
      return;
    setPending("order:" + o.id);
    try {
      await api("/api/billing/orders/" + o.id + "/confirm", { method: "POST", body: {} });
      toast(tr("订单已确认，套餐已生效"));
      await load();
    } catch (e) {
      toast(tr("确认失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setPending("");
    }
  }

  async function cancelOrder(o: Order) {
    if (pending) return;
    if (
      !(await confirmDialog({
        title: tr("取消订单"),
        message: tr("取消订单 #{id}？", { id: o.id }),
        confirmText: tr("取消订单"),
        cancelText: tr("保留"),
        danger: true,
      }))
    )
      return;
    setPending("order:" + o.id);
    try {
      await api("/api/billing/orders/" + o.id, { method: "DELETE" });
      toast(tr("订单已取消"));
      await load();
    } catch (e) {
      toast(tr("取消失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setPending("");
    }
  }

  async function createInvite() {
    if (pending) return;
    if (!invEmail.trim()) {
      toast(tr("请输入被邀请人邮箱"), true);
      return;
    }
    setPending("invite:new");
    try {
      const res = await api<{ invite?: Invite; invite_url?: string; email_sent?: boolean }>(
        "/api/team/invites",
        { method: "POST", body: { email: invEmail.trim(), role: invRole } },
      );
      setInvEmail("");
      setInviteUrl(res.invite_url || "");
      toast(res.email_sent ? tr("邀请邮件已发送") : tr("邀请已创建，请复制邀请链接发送给对方"));
      await load();
    } catch (e) {
      toast(tr("创建邀请失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setPending("");
    }
  }

  async function revokeInvite(inv: Invite) {
    if (pending) return;
    if (
      !(await confirmDialog({
        title: tr("撤销邀请"),
        message: tr("撤销发给 {email} 的邀请？", { email: inv.email }),
        confirmText: tr("撤销"),
        danger: true,
      }))
    )
      return;
    setPending("invite:" + inv.id);
    try {
      await api("/api/team/invites/" + inv.id, { method: "DELETE" });
      toast(tr("邀请已撤销"));
      await load();
    } catch (e) {
      toast(tr("撤销失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setPending("");
    }
  }

  async function acceptInvite() {
    if (!inviteToken) return;
    setAccepting(true);
    try {
      await api("/api/team/invites/accept", { method: "POST", body: { token: inviteToken } });
      toast(tr("已加入团队"));
      setInviteToken("");
      try {
        window.history.replaceState(null, "", "#team");
      } catch {
        /* ignore */
      }
      navigate("team");
      await load();
    } catch (e) {
      toast(tr("接受邀请失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setAccepting(false);
    }
  }

  async function createTeam() {
    if (pending) return;
    setPending("team:new");
    try {
      await api("/api/team", {
        method: "POST",
        body: { name: tmName.trim(), plan: tmPlan },
      });
      setTmName("");
      toast(tr("团队已创建"));
      await load();
    } catch (e) {
      toast(tr("创建失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setPending("");
    }
  }

  async function renameTeam() {
    if (!team || pending) return;
    const raw = await promptDialog({
      title: tr("重命名团队"),
      message: tr("输入新的团队名称："),
      label: tr("团队名称"),
      defaultValue: team.name,
      confirmText: tr("保存"),
    });
    if (raw === null) return;
    const name = raw.trim();
    if (!name) {
      toast(tr("请填写团队名称"), true);
      return;
    }
    setPending("team:rename");
    try {
      await api("/api/team", { method: "PATCH", body: { name } });
      toast(tr("团队已重命名"));
      await load();
    } catch (e) {
      toast(tr("重命名失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setPending("");
    }
  }

  async function leaveOrDisbandTeam() {
    if (!team || pending) return;
    const disband = team.owner_id === user?.id || isAdmin;
    const ok = await confirmDialog({
      title: disband ? tr("解散团队") : tr("退出团队"),
      message: disband
        ? tr("解散团队「{name}」？所有成员将被移出，待处理邀请将失效。此操作不可恢复。", { name: team.name })
        : tr("退出团队「{name}」？", { name: team.name }),
      confirmText: disband ? tr("解散") : tr("退出"),
      danger: true,
    });
    if (!ok) return;
    setPending("team:leave");
    try {
      await api("/api/team", { method: "DELETE" });
      toast(disband ? tr("团队已解散") : tr("已退出团队"));
      await load();
    } catch (e) {
      toast(tr("操作失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setPending("");
    }
  }

  async function changeMemberRole(m: Member, role: string) {
    if (pending || !role || role === m.role) return;
    setPending("role:" + m.user_id);
    try {
      await api("/api/team/members/" + m.user_id, { method: "PATCH", body: { role } });
      toast(tr("角色已更新"));
      await load();
    } catch (e) {
      toast(tr("更新失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setPending("");
    }
  }

  async function refundInvoice(inv: Invoice) {
    if (pending) return;
    const ok = await confirmDialog({
      title: tr("发票退款"),
      message: tr("对发票 {number} 执行退款？此操作不可恢复。", { number: inv.number }),
      confirmText: tr("退款"),
      danger: true,
    });
    if (!ok) return;
    setPending("invoice:" + inv.id);
    try {
      await api("/api/billing/invoices/" + inv.id + "/refund", { method: "POST", body: {} });
      toast(tr("退款已处理"));
      await load();
    } catch (e) {
      toast(tr("退款失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setPending("");
    }
  }

  async function addMember() {
    if (pending) return;
    setPending("member:new");
    try {
      await api("/api/team/members", {
        method: "POST",
        body: { email: tmEmail.trim(), role: tmRole },
      });
      setTmEmail("");
      toast(tr("成员已添加"));
      await load();
    } catch (e) {
      toast(tr("添加失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setPending("");
    }
  }

  async function removeMember(m: Member) {
    if (pending) return;
    if (
      !(await confirmDialog({
        title: tr("移出成员"),
        message: tr("将该成员移出团队？"),
        confirmText: tr("移出"),
        danger: true,
      }))
    )
      return;
    setPending("member:" + m.user_id);
    try {
      await api("/api/team/members/" + m.user_id, { method: "DELETE" });
      toast(tr("已移除"));
      await load();
    } catch (e) {
      toast(tr("移除失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setPending("");
    }
  }

  if (loading) return <div className="loading">{tr("加载中…")}</div>;

  const cur = sub.plan || "free";
  const quota = Number(sub.monthly_tokens || 0);
  const used = Number(sub.used_tokens || 0);
  const pct = quota > 0 ? Math.min(100, Math.round((used / quota) * 100)) : 0;

  return (
    <>
      {inviteToken ? (
        <div className="panel" style={{ marginBottom: 16 }}>
          <div className="panel-head">
            <h2>{tr("团队邀请")}</h2>
          </div>
          <p className="panel-sub">{tr("你收到了一份团队邀请，接受后将加入对方团队并共享团队套餐。")}</p>
          <button type="button" className="btn" disabled={accepting} onClick={() => void acceptInvite()}>
            {accepting ? tr("处理中…") : tr("接受团队邀请")}
          </button>
        </div>
      ) : null}
      <div className="panel">
        <div className="panel-head">
          <h2>{tr("订阅与套餐")}</h2>
          <span className="muted">{tr("当前：{plan}", { plan: cur })}</span>
        </div>
        <div className="cards" style={{ marginBottom: 10 }}>
          <div className="card">
            <div className="k">{tr("当前套餐")}</div>
            <div className="v">{cur}</div>
            <div className="sub">{tr("自选套餐（支付由外部完成）")}</div>
          </div>
          <div className="card">
            <div className="k">{tr("本月已用 Tokens")}</div>
            <div className="v">{fmtNum(used)}</div>
            <div className="sub">
              {quota > 0 ? tr("配额 {quota}（{pct}%）", { quota: fmtNum(quota), pct }) : tr("配额不限")}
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
                  <th>{tr("套餐")}</th>
                  <th>{tr("价格")}</th>
                  <th>{tr("月度 Tokens")}</th>
                  <th>{tr("席位数")}</th>
                  <th>{tr("特性")}</th>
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
                        {active ? <span className="badge ok">{tr("当前套餐")}</span> : null}
                      </td>
                      <td>{tr("{price}/月", { price: fmtUSD((p.price_cents || 0) / 100) })}</td>
                      <td>{p.monthly_tokens ? fmtNum(p.monthly_tokens) : tr("不限")}</td>
                      <td>{p.max_seats ? tr("{n} 人", { n: fmtNum(p.max_seats) }) : "—"}</td>
                      <td>{joinNames(p.features || []) || "—"}</td>
                      <td>
                        <button
                          type="button"
                          className="btn ghost sm"
                          disabled={active || !!pending}
                          onClick={() => void switchPlan(p.id)}
                        >
                          {pending === "plan:" + p.id ? tr("处理中…") : tr("切换")}</button>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        ) : (
          <div className="empty">{tr("服务端未配置套餐（config.json 的 billing.plans）")}</div>
        )}
      </div>

      <div className="panel" style={{ marginTop: 16 }}>
        <div className="panel-head">
          <h2>{tr("计费订单")}</h2>
          <span className="muted">{tr("{n} 笔", { n: fmtNum(orders.length) })}</span>
        </div>
        {orders.length ? (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>{tr("订单")}</th>
                  <th>{tr("套餐")}</th>
                  <th>{tr("金额")}</th>
                  <th>{tr("状态")}</th>
                  <th>{tr("创建时间")}</th>
                  <th>{tr("操作")}</th>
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
                          <button
                            type="button"
                            className="btn ghost sm"
                            disabled={pending === "order:" + o.id}
                            onClick={() => void cancelOrder(o)}
                          >
                            {pending === "order:" + o.id ? tr("处理中…") : tr("取消")}</button>
                          {isAdmin ? (
                            <>
                              {" "}
                              <button
                                type="button"
                                className="btn sm"
                                disabled={pending === "order:" + o.id}
                                onClick={() => void confirmOrder(o)}
                              >
                                {tr("确认收款")}</button>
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
          <div className="empty">{tr("还没有订单")}</div>
        )}
      </div>

      <div className="panel" style={{ marginTop: 16 }}>
        <div className="panel-head">
          <h2>{tr("发票记录")}</h2>
          <span className="muted">{tr("{n} 张", { n: fmtNum(invoices.length) })}</span>
        </div>
        {invoices.length ? (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>{tr("发票号")}</th>
                  <th>{tr("套餐")}</th>
                  <th>{tr("金额")}</th>
                  <th>{tr("状态")}</th>
                  <th>{tr("创建时间")}</th>
                  <th>{tr("操作")}</th>
                </tr>
              </thead>
              <tbody>
                {invoices.map((inv) => (
                  <tr key={inv.id}>
                    <td className="mono">{inv.number}</td>
                    <td>{inv.plan}</td>
                    <td>{fmtUSD((inv.amount_cents || 0) / 100)}</td>
                    <td>
                      <span className={"badge " + (inv.status === "paid" ? "ok" : "")}>{inv.status}</span>
                    </td>
                    <td>{fmtTime(inv.created_at)}</td>
                    <td className="nowrap">
                      {isAdmin && inv.status === "paid" ? (
                        <button
                          type="button"
                          className="btn danger sm"
                          disabled={pending === "invoice:" + inv.id}
                          onClick={() => void refundInvoice(inv)}
                        >
                          {pending === "invoice:" + inv.id ? tr("处理中…") : tr("退款")}
                        </button>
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
          <div className="empty">{tr("暂无发票记录")}</div>
        )}
      </div>

      {team ? (
        <div className="panel" style={{ marginTop: 16 }}>
          <div className="panel-head">
            <h2>{tr("团队：{name}", { name: team.name })}</h2>
            <div className="nowrap">
              <span className="badge accent">{team.plan || "free"}</span>{" "}
              {team.owner_id === user?.id || isAdmin ? (
                <button
                  type="button"
                  className="btn ghost sm"
                  disabled={!!pending}
                  onClick={() => void renameTeam()}
                >
                  {tr("重命名")}
                </button>
              ) : null}{" "}
              <button
                type="button"
                className="btn danger sm"
                disabled={!!pending}
                onClick={() => void leaveOrDisbandTeam()}
              >
                {team.owner_id === user?.id || isAdmin ? tr("解散团队") : tr("退出团队")}
              </button>
            </div>
          </div>
          <p className="panel-sub">
            {tr("团队成员共享团队套餐的月度 Token 池；拥有者可添加/移除成员（受套餐席位上限约束）。")}</p>
          <div className="inline-form">
            <div className="field">
              <label>{tr("成员邮箱")}</label>
              <input
                type="email"
                placeholder="member@example.com"
                value={tmEmail}
                onChange={(e) => setTmEmail(e.target.value)}
              />
            </div>
            <div className="field small">
              <label>{tr("角色")}</label>
              <select value={tmRole} onChange={(e) => setTmRole(e.target.value)}>
                <option value="member">member</option>
                <option value="admin">admin</option>
              </select>
            </div>
            <button
              type="button"
              className="btn"
              disabled={pending === "member:new"}
              onClick={() => void addMember()}
            >
              {pending === "member:new" ? tr("处理中…") : tr("添加成员")}</button>
          </div>
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>ID</th>
                  <th>{tr("邮箱")}</th>
                  <th>{tr("名称")}</th>
                  <th>{tr("角色")}</th>
                  <th>{tr("操作")}</th>
                </tr>
              </thead>
              <tbody>
                {members.map((m) => (
                  <tr key={m.user_id}>
                    <td>{fmtNum(m.user_id)}</td>
                    <td>{m.email || ""}</td>
                    <td>{m.name || "—"}</td>
                    <td>
                      {m.role === "owner" ? (
                        <span className="badge">{m.role}</span>
                      ) : (
                        <select
                          value={m.role || "member"}
                          disabled={pending === "role:" + m.user_id}
                          onChange={(e) => void changeMemberRole(m, e.target.value)}
                        >
                          <option value="member">member</option>
                          <option value="admin">admin</option>
                        </select>
                      )}
                    </td>
                    <td>
                      {m.role === "owner" ? (
                        <span className="muted">{tr("拥有者不可移除")}</span>
                      ) : (
                        <button
                          type="button"
                          className="btn danger sm"
                          disabled={pending === "member:" + m.user_id}
                          onClick={() => void removeMember(m)}
                        >
                          {pending === "member:" + m.user_id ? tr("处理中…") : tr("移除")}</button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <div className="panel-head" style={{ marginTop: 18 }}>
            <h2>{tr("成员邀请")}</h2>
            <span className="muted">{tr("{n} 个待接受", { n: fmtNum(invites.filter((i) => !i.accepted_at).length) })}</span>
          </div>
          <p className="panel-sub">{tr("邀请链接 7 天内有效；对方登录后用被邀请的邮箱打开链接即可加入团队。")}</p>
          <div className="inline-form">
            <div className="field">
              <label>{tr("被邀请人邮箱")}</label>
              <input
                type="email"
                placeholder="newmember@example.com"
                value={invEmail}
                onChange={(e) => setInvEmail(e.target.value)}
              />
            </div>
            <div className="field small">
              <label>{tr("角色")}</label>
              <select value={invRole} onChange={(e) => setInvRole(e.target.value)}>
                <option value="member">member</option>
                <option value="admin">admin</option>
              </select>
            </div>
            <button
              type="button"
              className="btn"
              disabled={pending === "invite:new"}
              onClick={() => void createInvite()}
            >
              {pending === "invite:new" ? tr("处理中…") : tr("创建邀请")}</button>
          </div>
          {inviteUrl ? (
            <div className="field">
              <label>{tr("邀请链接（请复制发送给对方）")}</label>
              <input readOnly value={inviteUrl} className="mono" onFocus={(e) => e.currentTarget.select()} />
            </div>
          ) : null}
          {invites.length ? (
            <div className="table-wrap">
              <table>
                <thead>
                  <tr>
                    <th>{tr("邮箱")}</th>
                    <th>{tr("角色")}</th>
                    <th>{tr("状态")}</th>
                    <th>{tr("过期时间")}</th>
                    <th>{tr("操作")}</th>
                  </tr>
                </thead>
                <tbody>
                  {invites.map((inv) => (
                    <tr key={inv.id}>
                      <td>{inv.email}</td>
                      <td>
                        <span className="badge">{inv.role}</span>
                      </td>
                      <td>{inv.accepted_at ? <span className="badge ok">{tr("已接受")}</span> : <span className="badge accent">{tr("待接受")}</span>}</td>
                      <td>{fmtTime(inv.expires_at)}</td>
                      <td>
                        {inv.accepted_at ? (
                          <span className="muted">—</span>
                        ) : (
                          <button
                            type="button"
                            className="btn danger sm"
                            disabled={pending === "invite:" + inv.id}
                            onClick={() => void revokeInvite(inv)}
                          >
                            {pending === "invite:" + inv.id ? tr("处理中…") : tr("撤销")}</button>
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
            <h2>{tr("我的团队")}</h2>
          </div>
          <p className="panel-sub">{tr("还没有加入团队。创建一个团队即可与同事共享套餐与 Token 池。")}</p>
          <div className="inline-form">
            <div className="field">
              <label>{tr("团队名称")}</label>
              <input
                placeholder={tr("Acme 团队")}
                value={tmName}
                onChange={(e) => setTmName(e.target.value)}
              />
            </div>
            <div className="field small">
              <label>{tr("套餐")}</label>
              <select value={tmPlan} onChange={(e) => setTmPlan(e.target.value)}>
                {plans.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name || p.id}
                  </option>
                ))}
              </select>
            </div>
            <button
              type="button"
              className="btn"
              disabled={pending === "team:new"}
              onClick={() => void createTeam()}
            >
              {pending === "team:new" ? tr("处理中…") : tr("创建团队")}</button>
          </div>
        </div>
      )}
    </>
  );
}
