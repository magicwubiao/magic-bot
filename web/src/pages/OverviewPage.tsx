import { useEffect, useState } from "react";
import { api, errMsg } from "../api";
import { useApp } from "../context";
import { BarChart } from "../components/Charts";
import { fmtBytes, fmtNum, fmtUSD } from "../utils";

interface UsageSummary {
  totals?: { requests?: number; errors?: number; total_tokens?: number; prompt_tokens?: number; completion_tokens?: number; cost_usd?: number };
  daily?: Array<Record<string, unknown>>;
  monthly_token_quota?: number;
  monthly_tokens?: number;
}

export function OverviewPage() {
  const { bots, isAdmin } = useApp();
  const [usage, setUsage] = useState<UsageSummary | null>(null);
  const [stats, setStats] = useState<any>(null);
  const [users, setUsers] = useState<any[]>([]);
  const [error, setError] = useState("");

  useEffect(() => {
    let alive = true;
    async function load() {
      try {
        const [u, s, usr] = await Promise.all([
          api<UsageSummary>("/api/usage/summary?days=7" + (isAdmin ? "&all=1" : "")).catch((e) => {
            throw e;
          }),
          isAdmin ? api<any>("/api/stats").catch(() => null) : Promise.resolve(null),
          isAdmin ? api<any>("/api/admin/users").catch(() => ({ users: [] })) : Promise.resolve(null),
        ]);
        if (!alive) return;
        setUsage(u);
        setStats(s);
        setUsers((usr && usr.users) || []);
      } catch (e) {
        if (alive) setError(errMsg(e));
      }
    }
    void load();
    return () => {
      alive = false;
    };
  }, [isAdmin]);

  if (error) return <div className="error-box">加载失败：{error}</div>;
  if (!usage) return <div className="loading">加载中…</div>;

  const totals = usage.totals || {};
  const daily = usage.daily || [];
  const quota = Number(usage.monthly_token_quota || 0);
  const monthTokens = Number(usage.monthly_tokens || 0);
  const pct = quota > 0 ? Math.min(100, Math.round((monthTokens / quota) * 100)) : 0;
  const adminCount = users.filter((u) => u.role === "admin").length;

  return (
    <>
      <div className="cards">
        <div className="card">
          <div className="k">机器人</div>
          <div className="v">{fmtNum(bots.length)}</div>
          <div className="sub">{bots.map((b) => b.name).join("、") || "未配置"}</div>
        </div>
        <div className="card">
          <div className="k">近 7 天请求</div>
          <div className="v">{fmtNum(totals.requests)}</div>
          <div className="sub">错误 {fmtNum(totals.errors)}</div>
        </div>
        <div className="card">
          <div className="k">近 7 天 Tokens</div>
          <div className="v">{fmtNum(totals.total_tokens)}</div>
          <div className="sub">
            输入 {fmtNum(totals.prompt_tokens)} / 输出 {fmtNum(totals.completion_tokens)}
          </div>
        </div>
        <div className="card">
          <div className="k">近 7 天费用</div>
          <div className="v">{fmtUSD(totals.cost_usd)}</div>
          <div className="sub">按配置单价估算</div>
        </div>
        {isAdmin ? (
          <div className="card">
            <div className="k">注册用户</div>
            <div className="v">{fmtNum(users.length)}</div>
            <div className="sub">管理员 {adminCount} 人</div>
          </div>
        ) : null}
        <div className="card">
          <div className="k">当月已用 Tokens</div>
          <div className="v">{fmtNum(monthTokens)}</div>
          <div className="sub">
            {quota > 0 ? `配额 ${fmtNum(quota)}（${pct}%）` : isAdmin ? "全部用户汇总" : "未设置配额上限"}
          </div>
        </div>
      </div>

      {quota > 0 ? (
        <div className="panel" style={{ marginBottom: 16 }}>
          <div className="panel-head" style={{ marginBottom: 4 }}>
            <h2>当月配额使用</h2>
            <span className="muted">
              {fmtNum(monthTokens)} / {fmtNum(quota)} tokens
            </span>
          </div>
          <div className="progress">
            <i style={{ width: pct + "%" }} />
          </div>
        </div>
      ) : null}

      <div className="panel">
        <div className="panel-head">
          <h2>近 7 天 Token 消耗</h2>
          <span className="muted">按 UTC 日期统计</span>
        </div>
        <BarChart daily={daily} field="total_tokens" label="Token 消耗" />
      </div>

      <div className="panel">
        <div className="panel-head">
          <h2>机器人列表</h2>
        </div>
        {bots.length ? (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>名称</th>
                  <th>模型</th>
                  <th>工具</th>
                  <th>默认</th>
                </tr>
              </thead>
              <tbody>
                {bots.map((b) => (
                  <tr key={b.name}>
                    <td>
                      <strong>{b.name}</strong>
                    </td>
                    <td className="mono">{b.model || "—"}</td>
                    <td>
                      {b.tools && b.tools.length ? (
                        b.tools.map((t) => (
                          <span key={t} className="badge" style={{ marginRight: 4 }}>
                            {t}
                          </span>
                        ))
                      ) : (
                        <span className="muted">无</span>
                      )}
                    </td>
                    <td>{b.default ? <span className="badge ok">默认</span> : null}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <div className="empty">尚未配置机器人</div>
        )}
      </div>

      {stats ? (
        <div className="panel">
          <div className="panel-head">
            <h2>运行状态</h2>
            <span className="muted">版本 {stats.version || ""}</span>
          </div>
          <div className="two-col">
            <div>
              <table>
                <tbody>
                  <tr>
                    <th>运行时长</th>
                    <td>{fmtNum(Math.round((stats.uptime_seconds || 0) / 60))} 分钟</td>
                  </tr>
                  <tr>
                    <th>Goroutines</th>
                    <td>{fmtNum(stats.goroutines)}</td>
                  </tr>
                  <tr>
                    <th>内存占用</th>
                    <td>
                      {fmtBytes(stats.memory_alloc_bytes)} / {fmtBytes(stats.memory_sys_bytes)}
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
            <div>
              <table>
                <tbody>
                  {bots.map((b) => (
                    <tr key={b.name}>
                      <th>{b.name}</th>
                      <td>{b.model || ""}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </div>
        </div>
      ) : null}
    </>
  );
}
