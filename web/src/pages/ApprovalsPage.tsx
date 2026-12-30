import { t as tr } from "../i18n";
import { useCallback, useEffect, useState } from "react";
import { api, errMsg } from "../api";
import { useApp } from "../context";
import { fmtTime } from "../utils";

interface Approval {
  id: string;
  bot?: string;
  tool: string;
  args?: string;
  status: string;
  requested_at?: string;
  resolved_by?: string;
  reason?: string;
}

export function ApprovalsPage() {
  const { toast } = useApp();
  const [list, setList] = useState<Approval[]>([]);
  const [loading, setLoading] = useState(true);
  const [resolving, setResolving] = useState("");

  const load = useCallback(async () => {
    try {
      const data = await api<{ approvals?: Approval[] }>("/api/approvals?limit=100");
      setList(data.approvals || []);
    } catch (e) {
      toast(tr("加载失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setLoading(false);
    }
  }, [toast]);

  useEffect(() => {
    void load();
    const timer = window.setInterval(() => void load(), 6000);
    return () => window.clearInterval(timer);
  }, [load]);

  async function resolve(a: Approval, approve: boolean) {
    if (resolving) return;
    setResolving(a.id + (approve ? ":yes" : ":no"));
    try {
      await api("/api/approvals/" + encodeURIComponent(a.id) + "/resolve", {
        method: "POST",
        body: { approve, reason: approve ? "approved in console" : "rejected in console" },
      });
      toast(approve ? tr("已通过") : tr("已拒绝"));
      await load();
    } catch (e) {
      toast(tr("操作失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setResolving("");
    }
  }

  return (
    <div className="panel">
      <div className="panel-head">
        <h2>{tr("人工审批")}</h2>
        <button type="button" className="btn ghost sm" onClick={() => void load()}>
          {tr("刷新")}</button>
      </div>
      <p className="panel-sub">
        {tr("命中 ask_first 策略的高风险工具调用（如 shell_exec、workspace_delete、email_send）会暂停等待人工裁决；超时或拒绝则不会执行。列表每 6 秒自动刷新。")}</p>
      {loading ? (
        <div className="loading">{tr("加载中…")}</div>
      ) : list.length ? (
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th>{tr("时间")}</th>
                <th>{tr("机器人")}</th>
                <th>{tr("工具")}</th>
                <th>{tr("参数")}</th>
                <th>{tr("状态")}</th>
                <th>{tr("操作")}</th>
              </tr>
            </thead>
            <tbody>
              {list.map((a) => {
                const st = a.status || "";
                const badge =
                  st === "approved" ? "ok" : st === "pending" ? "warn" : st === "rejected" ? "danger" : "";
                return (
                  <tr key={a.id}>
                    <td className="nowrap">{fmtTime(a.requested_at)}</td>
                    <td>{a.bot || "—"}</td>
                    <td>
                      <span className="badge">{a.tool}</span>
                    </td>
                    <td className="mono">{a.args || ""}</td>
                    <td>
                      <span className={"badge " + badge}>{st}</span>
                    </td>
                    <td>
                      {st === "pending" ? (
                        <>
                          <button
                            type="button"
                            className="btn sm"
                            disabled={!!resolving}
                            onClick={() => void resolve(a, true)}
                          >
                            {resolving === a.id + ":yes" ? tr("处理中…") : tr("通过")}
                          </button>{" "}
                          <button
                            type="button"
                            className="btn danger sm"
                            disabled={!!resolving}
                            onClick={() => void resolve(a, false)}
                          >
                            {resolving === a.id + ":no" ? tr("处理中…") : tr("拒绝")}
                          </button>
                        </>
                      ) : (
                        <span className="muted">
                          {a.resolved_by || ""}
                          {a.reason ? " · " + a.reason : ""}
                        </span>
                      )}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      ) : (
        <div className="empty">{tr("暂无审批请求")}</div>
      )}
    </div>
  );
}
