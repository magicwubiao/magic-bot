import { t as tr } from "../i18n";
import { useEffect, useState } from "react";
import { api, errMsg } from "../api";
import { useApp } from "../context";
import { BarChart } from "../components/Charts";
import { confirmDialog } from "../components/Dialog";
import { fmtMicrosToUSD, fmtNum, fmtTime, fmtUSD } from "../utils";

interface Totals {
  requests?: number;
  errors?: number;
  total_tokens?: number;
  prompt_tokens?: number;
  completion_tokens?: number;
  cost_usd?: number;
  cost_micros?: number;
}

interface BreakdownRow {
  key: string;
  requests?: number;
  prompt_tokens?: number;
  completion_tokens?: number;
  total_tokens?: number;
  cost_usd?: number;
}

interface Summary {
  from?: string;
  to?: string;
  totals?: Totals;
  daily?: Array<Record<string, unknown>>;
  monthly_token_quota?: number;
  monthly_tokens?: number;
  by_model?: BreakdownRow[];
  by_bot?: BreakdownRow[];
}

interface UsageEvent {
  created_at?: string;
  bot?: string;
  model?: string;
  prompt_tokens?: number;
  completion_tokens?: number;
  total_tokens?: number;
  cost_micros?: number;
  outcome?: string;
  latency_ms?: number;
  request_id?: string;
}

interface PricingRow {
  prompt_per_million?: number;
  completion_per_million?: number;
}

export function UsagePage() {
  const { isAdmin, toast } = useApp();
  const [days, setDays] = useState(30);
  const [allUsers, setAllUsers] = useState(false);
  const [summary, setSummary] = useState<Summary | null>(null);
  const [events, setEvents] = useState<UsageEvent[]>([]);
  const [pricing, setPricing] = useState<Record<string, PricingRow>>({});
  const [overrides, setOverrides] = useState<Array<{ model: string; prompt_per_million?: number; completion_per_million?: number }>>([]);
  const [ovModel, setOvModel] = useState("");
  const [ovPrompt, setOvPrompt] = useState("");
  const [ovCompletion, setOvCompletion] = useState("");
  const [tick, setTick] = useState(0);
  const [error, setError] = useState("");
  const [savingOv, setSavingOv] = useState(false);
  const [removingOv, setRemovingOv] = useState("");

  useEffect(() => {
    let alive = true;
    async function load() {
      try {
        const all = isAdmin && allUsers ? "&all=1" : "";
        const [s, e, p] = await Promise.all([
          api<Summary>("/api/usage/summary?days=" + days + all),
          api<{ events?: UsageEvent[] }>("/api/usage/events?limit=50" + all),
          api<{ pricing?: Record<string, PricingRow>; overrides?: Array<{ model: string; prompt_per_million?: number; completion_per_million?: number }> }>("/api/pricing").catch(() => ({ pricing: {}, overrides: [] })),
        ]);
        if (!alive) return;
        setSummary(s || {});
        setEvents((e && e.events) || []);
        setPricing((p && p.pricing) || {});
        setOverrides((p && p.overrides) || []);
        setError("");
      } catch (err) {
        if (alive) setError(errMsg(err));
      }
    }
    void load();
    return () => {
      alive = false;
    };
  }, [days, allUsers, isAdmin, tick]);

  if (error) return <div className="error-box">{tr("加载失败：{error}", { error })}</div>;
  if (!summary) return <div className="loading">{tr("加载中…")}</div>;

  const t = summary.totals || {};
  const daily = summary.daily || [];
  const quota = Number(summary.monthly_token_quota || 0);
  const monthTokens = Number(summary.monthly_tokens || 0);
  const pct = quota > 0 ? Math.min(100, Math.round((monthTokens / quota) * 100)) : 0;
  const params = Object.keys(pricing);

  async function saveOverride() {
    if (savingOv) return;
    if (!ovModel.trim()) {
      toast(tr("请输入模型名称"), true);
      return;
    }
    setSavingOv(true);
    try {
      await api("/api/pricing/" + encodeURIComponent(ovModel.trim()), {
        method: "PUT",
        body: {
          prompt_per_million: Number(ovPrompt || 0),
          completion_per_million: Number(ovCompletion || 0),
        },
      });
      setOvModel("");
      setOvPrompt("");
      setOvCompletion("");
      toast(tr("已保存"));
      setTick((t) => t + 1);
    } catch (err) {
      toast(tr("保存单价失败：{error}", { error: errMsg(err) }), true);
    } finally {
      setSavingOv(false);
    }
  }

  async function removeOverride(model: string) {
    if (removingOv) return;
    if (
      !(await confirmDialog({
        title: tr("删除单价覆盖"),
        message: tr("删除模型 {model} 的单价覆盖？", { model: model }),
        confirmText: tr("删除"),
        danger: true,
      }))
    )
      return;
    setRemovingOv(model);
    try {
      await api("/api/pricing/" + encodeURIComponent(model), { method: "DELETE" });
      toast(tr("已删除"));
      setTick((t) => t + 1);
    } catch (err) {
      toast(tr("删除单价失败：{error}", { error: errMsg(err) }), true);
    } finally {
      setRemovingOv("");
    }
  }

  function breakdown(rows: BreakdownRow[] | undefined, title: string) {
    if (!rows || !rows.length) return <div className="empty">{tr("暂无数据")}</div>;
    return (
      <div className="table-wrap">
        <table>
          <thead>
            <tr>
              <th>{title}</th>
              <th>{tr("请求")}</th>
              <th>{tr("输入 Tokens")}</th>
              <th>{tr("输出 Tokens")}</th>
              <th>{tr("总 Tokens")}</th>
              <th>{tr("费用")}</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((r) => (
              <tr key={r.key}>
                <td>
                  <strong>{r.key}</strong>
                </td>
                <td>{fmtNum(r.requests)}</td>
                <td>{fmtNum(r.prompt_tokens)}</td>
                <td>{fmtNum(r.completion_tokens)}</td>
                <td>{fmtNum(r.total_tokens)}</td>
                <td>{fmtUSD(r.cost_usd)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    );
  }

  return (
    <>
      <div className="panel" style={{ marginBottom: 16 }}>
        <div className="inline-form" style={{ margin: 0, alignItems: "flex-end" }}>
          <div className="field small" style={{ flex: "0 0 150px" }}>
            <label>{tr("统计区间")}</label>
            <select value={days} onChange={(e) => setDays(Number(e.target.value) || 30)}>
              {[7, 30, 90].map((d) => (
                <option key={d} value={d}>
                  {tr("近 {n} 天", { n: d })}
                </option>
              ))}
            </select>
          </div>
          {isAdmin ? (
            <label className="check-label">
              <input
                type="checkbox"
                checked={allUsers}
                onChange={(e) => setAllUsers(e.target.checked)}
              />
              {tr("查看全部用户")}</label>
          ) : null}
          <span className="muted" style={{ paddingBottom: 8 }}>
            {summary.from || ""} ~ {summary.to || ""}
          </span>
        </div>
      </div>

      <div className="cards">
        <div className="card">
          <div className="k">{tr("请求数")}</div>
          <div className="v">{fmtNum(t.requests)}</div>
          <div className="sub">{tr("错误 {n}", { n: fmtNum(t.errors) })}</div>
        </div>
        <div className="card">
          <div className="k">{tr("总 Tokens")}</div>
          <div className="v">{fmtNum(t.total_tokens)}</div>
          <div className="sub">
            {tr("输入 {input} / 输出 {output}", {
              input: fmtNum(t.prompt_tokens),
              output: fmtNum(t.completion_tokens),
            })}
          </div>
        </div>
        <div className="card">
          <div className="k">{tr("费用")}</div>
          <div className="v">{fmtUSD(t.cost_usd)}</div>
          <div className="sub">{tr("后台记账 {n} μ$", { n: fmtNum(t.cost_micros) })}</div>
        </div>
        <div className="card">
          <div className="k">{tr("当月 Tokens")}</div>
          <div className="v">{fmtNum(monthTokens)}</div>
          <div className="sub">{quota > 0 ? tr("配额 {quota}（{pct}%）", { quota: fmtNum(quota), pct }) : tr("未设配额")}</div>
        </div>
      </div>

      {quota > 0 ? (
        <div className="panel" style={{ marginBottom: 16 }}>
          <div className="panel-head" style={{ marginBottom: 4 }}>
            <h2>{tr("当月配额使用")}</h2>
            <span className="muted">
              {fmtNum(monthTokens)} / {fmtNum(quota)}
            </span>
          </div>
          <div className="progress">
            <i style={{ width: pct + "%" }} />
          </div>
        </div>
      ) : null}

      <div className="two-col" style={{ marginBottom: 16 }}>
        <div className="panel">
          <div className="panel-head">
            <h2>{tr("每日 Tokens")}</h2>
          </div>
          <BarChart daily={daily} field="total_tokens" label={tr("每日 Tokens")} />
        </div>
        <div className="panel">
          <div className="panel-head">
            <h2>{tr("每日费用")}</h2>
          </div>
          <BarChart daily={daily} field="cost_usd" money color="#7a5cff" label={tr("每日费用")} />
        </div>
      </div>

      <div className="two-col" style={{ marginBottom: 16 }}>
        <div className="panel">
          <div className="panel-head">
            <h2>{tr("按模型")}</h2>
          </div>
          {breakdown(summary.by_model, tr("模型"))}
        </div>
        <div className="panel">
          <div className="panel-head">
            <h2>{tr("按机器人 / 来源")}</h2>
          </div>
          {breakdown(summary.by_bot, tr("来源"))}
        </div>
      </div>

      <div className="panel" style={{ marginBottom: 16 }}>
        <div className="panel-head">
          <h2>{tr("最近调用明细")}</h2>
          <span className="muted">{tr("最多 50 条")}</span>
        </div>
        {events.length ? (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>{tr("时间")}</th>
                  <th>{tr("来源")}</th>
                  <th>{tr("模型")}</th>
                  <th>Tokens</th>
                  <th>{tr("费用")}</th>
                  <th>{tr("结果")}</th>
                  <th>{tr("耗时")}</th>
                  <th>{tr("请求 ID")}</th>
                </tr>
              </thead>
              <tbody>
                {events.map((ev, i) => (
                  <tr key={ev.request_id || i}>
                    <td className="nowrap">{fmtTime(ev.created_at)}</td>
                    <td>{ev.bot || "—"}</td>
                    <td className="mono">{ev.model || "—"}</td>
                    <td className="nowrap">
                      {fmtNum(ev.prompt_tokens)} + {fmtNum(ev.completion_tokens)} = {fmtNum(ev.total_tokens)}
                    </td>
                    <td className="nowrap">{fmtMicrosToUSD(ev.cost_micros)}</td>
                    <td>
                      {ev.outcome === "ok" ? (
                        <span className="badge ok">ok</span>
                      ) : (
                        <span className="badge danger">{ev.outcome || "error"}</span>
                      )}
                    </td>
                    <td className="nowrap">{fmtNum(ev.latency_ms)} ms</td>
                    <td className="mono">{ev.request_id || "—"}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <div className="empty">{tr("暂无调用记录")}</div>
        )}
      </div>

      <div className="panel">
        <div className="panel-head">
          <h2>{tr("计费单价")}</h2>
          <span className="muted">{tr("每百万 Token（USD）")}</span>
        </div>
        {params.length ? (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>{tr("模型")}</th>
                  <th>{tr("输入 / 百万")}</th>
                  <th>{tr("输出 / 百万")}</th>
                </tr>
              </thead>
              <tbody>
                {params.map((m) => {
                  const p = pricing[m] || {};
                  return (
                    <tr key={m}>
                      <td className="mono">{m}</td>
                      <td>${Number(p.prompt_per_million || 0).toFixed(2)}</td>
                      <td>${Number(p.completion_per_million || 0).toFixed(2)}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        ) : (
          <div className="empty">{tr("未配置计费单价（config.json 的 pricing 字段）")}</div>
        )}
        {isAdmin ? (
          <>
            <div className="panel-head" style={{ marginTop: 18 }}>
              <h2>{tr("数据库单价覆盖")}</h2>
              <span className="muted">{tr("覆盖 config.json 与网关记账单价")}</span>
            </div>
            {overrides.length ? (
              <div className="table-wrap">
                <table>
                  <thead>
                    <tr>
                      <th>{tr("模型")}</th>
                      <th>{tr("输入 / 百万")}</th>
                      <th>{tr("输出 / 百万")}</th>
                      <th>{tr("操作")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {overrides.map((o) => (
                      <tr key={o.model}>
                        <td className="mono">{o.model}</td>
                        <td>${Number(o.prompt_per_million || 0).toFixed(2)}</td>
                        <td>${Number(o.completion_per_million || 0).toFixed(2)}</td>
                        <td>
                          <button
                            type="button"
                            className="btn danger sm"
                            disabled={removingOv === o.model}
                            onClick={() => void removeOverride(o.model)}
                          >
                            {removingOv === o.model ? tr("处理中…") : tr("删除")}</button>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            ) : (
              <div className="empty">{tr("还没有覆盖项")}</div>
            )}
            <div className="inline-form" style={{ marginTop: 10 }}>
              <div className="field small">
                <label>{tr("模型")}</label>
                <input value={ovModel} onChange={(e) => setOvModel(e.target.value)} placeholder="gpt-4o-mini" />
              </div>
              <div className="field small">
                <label>{tr("输入单价 / 百万（USD）")}</label>
                <input value={ovPrompt} onChange={(e) => setOvPrompt(e.target.value)} placeholder="0.15" />
              </div>
              <div className="field small">
                <label>{tr("输出单价 / 百万（USD）")}</label>
                <input value={ovCompletion} onChange={(e) => setOvCompletion(e.target.value)} placeholder="0.60" />
              </div>
              <button type="button" className="btn" disabled={savingOv} onClick={() => void saveOverride()}>
                {savingOv ? tr("保存中…") : tr("保存覆盖")}</button>
            </div>
          </>
        ) : null}
      </div>
    </>
  );
}
