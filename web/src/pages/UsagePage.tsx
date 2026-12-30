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
  const { isAdmin } = useApp();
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

  if (error) return <div className="error-box">加载失败：{error}</div>;
  if (!summary) return <div className="loading">加载中…</div>;

  const t = summary.totals || {};
  const daily = summary.daily || [];
  const quota = Number(summary.monthly_token_quota || 0);
  const monthTokens = Number(summary.monthly_tokens || 0);
  const pct = quota > 0 ? Math.min(100, Math.round((monthTokens / quota) * 100)) : 0;
  const params = Object.keys(pricing);

  async function saveOverride() {
    if (!ovModel.trim()) {
      setError("请输入模型名称");
      return;
    }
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
      setTick((t) => t + 1);
    } catch (err) {
      setError("保存单价失败：" + errMsg(err));
    }
  }

  async function removeOverride(model: string) {
    if (
      !(await confirmDialog({
        title: "删除单价覆盖",
        message: "删除模型 " + model + " 的单价覆盖？",
        confirmText: "删除",
        danger: true,
      }))
    )
      return;
    try {
      await api("/api/pricing/" + encodeURIComponent(model), { method: "DELETE" });
      setTick((t) => t + 1);
    } catch (err) {
      setError("删除单价失败：" + errMsg(err));
    }
  }

  function breakdown(rows: BreakdownRow[] | undefined, title: string) {
    if (!rows || !rows.length) return <div className="empty">暂无数据</div>;
    return (
      <div className="table-wrap">
        <table>
          <thead>
            <tr>
              <th>{title}</th>
              <th>请求</th>
              <th>输入 Tokens</th>
              <th>输出 Tokens</th>
              <th>总 Tokens</th>
              <th>费用</th>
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
            <label>统计区间</label>
            <select value={days} onChange={(e) => setDays(Number(e.target.value) || 30)}>
              {[7, 30, 90].map((d) => (
                <option key={d} value={d}>
                  近 {d} 天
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
              查看全部用户
            </label>
          ) : null}
          <span className="muted" style={{ paddingBottom: 8 }}>
            {summary.from || ""} ~ {summary.to || ""}
          </span>
        </div>
      </div>

      <div className="cards">
        <div className="card">
          <div className="k">请求数</div>
          <div className="v">{fmtNum(t.requests)}</div>
          <div className="sub">错误 {fmtNum(t.errors)}</div>
        </div>
        <div className="card">
          <div className="k">总 Tokens</div>
          <div className="v">{fmtNum(t.total_tokens)}</div>
          <div className="sub">
            输入 {fmtNum(t.prompt_tokens)} / 输出 {fmtNum(t.completion_tokens)}
          </div>
        </div>
        <div className="card">
          <div className="k">费用</div>
          <div className="v">{fmtUSD(t.cost_usd)}</div>
          <div className="sub">后台记账 {fmtNum(t.cost_micros)} μ$</div>
        </div>
        <div className="card">
          <div className="k">当月 Tokens</div>
          <div className="v">{fmtNum(monthTokens)}</div>
          <div className="sub">{quota > 0 ? `配额 ${fmtNum(quota)}（${pct}%）` : "未设配额"}</div>
        </div>
      </div>

      {quota > 0 ? (
        <div className="panel" style={{ marginBottom: 16 }}>
          <div className="panel-head" style={{ marginBottom: 4 }}>
            <h2>当月配额使用</h2>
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
            <h2>每日 Tokens</h2>
          </div>
          <BarChart daily={daily} field="total_tokens" label="每日 Tokens" />
        </div>
        <div className="panel">
          <div className="panel-head">
            <h2>每日费用</h2>
          </div>
          <BarChart daily={daily} field="cost_usd" money color="#7a5cff" label="每日费用" />
        </div>
      </div>

      <div className="two-col" style={{ marginBottom: 16 }}>
        <div className="panel">
          <div className="panel-head">
            <h2>按模型</h2>
          </div>
          {breakdown(summary.by_model, "模型")}
        </div>
        <div className="panel">
          <div className="panel-head">
            <h2>按机器人 / 来源</h2>
          </div>
          {breakdown(summary.by_bot, "来源")}
        </div>
      </div>

      <div className="panel" style={{ marginBottom: 16 }}>
        <div className="panel-head">
          <h2>最近调用明细</h2>
          <span className="muted">最多 50 条</span>
        </div>
        {events.length ? (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>时间</th>
                  <th>来源</th>
                  <th>模型</th>
                  <th>Tokens</th>
                  <th>费用</th>
                  <th>结果</th>
                  <th>耗时</th>
                  <th>请求 ID</th>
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
          <div className="empty">暂无调用记录</div>
        )}
      </div>

      <div className="panel">
        <div className="panel-head">
          <h2>计费单价</h2>
          <span className="muted">每百万 Token（USD）</span>
        </div>
        {params.length ? (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>模型</th>
                  <th>输入 / 百万</th>
                  <th>输出 / 百万</th>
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
          <div className="empty">未配置计费单价（config.json 的 pricing 字段）</div>
        )}
        {isAdmin ? (
          <>
            <div className="panel-head" style={{ marginTop: 18 }}>
              <h2>数据库单价覆盖</h2>
              <span className="muted">覆盖 config.json 与网关记账单价</span>
            </div>
            {overrides.length ? (
              <div className="table-wrap">
                <table>
                  <thead>
                    <tr>
                      <th>模型</th>
                      <th>输入 / 百万</th>
                      <th>输出 / 百万</th>
                      <th>操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {overrides.map((o) => (
                      <tr key={o.model}>
                        <td className="mono">{o.model}</td>
                        <td>${Number(o.prompt_per_million || 0).toFixed(2)}</td>
                        <td>${Number(o.completion_per_million || 0).toFixed(2)}</td>
                        <td>
                          <button type="button" className="btn danger sm" onClick={() => void removeOverride(o.model)}>
                            删除
                          </button>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            ) : (
              <div className="empty">还没有覆盖项</div>
            )}
            <div className="inline-form" style={{ marginTop: 10 }}>
              <div className="field small">
                <label>模型</label>
                <input value={ovModel} onChange={(e) => setOvModel(e.target.value)} placeholder="gpt-4o-mini" />
              </div>
              <div className="field small">
                <label>输入单价 / 百万（USD）</label>
                <input value={ovPrompt} onChange={(e) => setOvPrompt(e.target.value)} placeholder="0.15" />
              </div>
              <div className="field small">
                <label>输出单价 / 百万（USD）</label>
                <input value={ovCompletion} onChange={(e) => setOvCompletion(e.target.value)} placeholder="0.60" />
              </div>
              <button type="button" className="btn" onClick={() => void saveOverride()}>
                保存覆盖
              </button>
            </div>
          </>
        ) : null}
      </div>
    </>
  );
}
