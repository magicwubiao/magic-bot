import { t as tr } from "../i18n";
import { useCallback, useEffect, useState } from "react";
import { api, errMsg } from "../api";
import { useApp } from "../context";
import { fmtNum } from "../utils";
import { confirmDialog } from "../components/Dialog";
import type { BotInfo } from "../types";

interface BotSpec {
  name?: string;
  display_name?: string;
  prompt?: string;
  model?: string;
  tools?: string[];
  skills?: string[];
  mcp_servers?: string[];
  knowledge_bases?: string[];
  connectors?: string[];
}

function splitList(v: string): string[] {
  return v
    .split(/[,，\s]+/)
    .map((s) => s.trim())
    .filter(Boolean);
}

export function BotsPage() {
  const { toast, loadBots, isAdmin, user } = useApp();
  const [list, setList] = useState<BotInfo[]>([]);
  const [loading, setLoading] = useState(true);
  const [editing, setEditing] = useState<string | null>(null);
  const [name, setName] = useState("");
  const [displayName, setDisplayName] = useState("");
  const [prompt, setPrompt] = useState("");
  const [model, setModel] = useState("");
  const [tools, setTools] = useState("");
  const [skills, setSkills] = useState("");
  const [mcp, setMcp] = useState("");
  const [kbs, setKbs] = useState("");
  const [connectors, setConnectors] = useState("");
  const [saving, setSaving] = useState(false);
  const [pending, setPending] = useState("");
  const [loadingSpec, setLoadingSpec] = useState(false);

  const load = useCallback(async () => {
    try {
      const data = await api<{ bots?: BotInfo[] }>("/api/bots");
      setList(data.bots || []);
    } catch (e) {
      toast(tr("加载失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setLoading(false);
    }
  }, [toast]);

  useEffect(() => {
    void load();
  }, [load]);

  function resetForm() {
    setEditing(null);
    setName("");
    setDisplayName("");
    setPrompt("");
    setModel("");
    setTools("");
    setSkills("");
    setMcp("");
    setKbs("");
    setConnectors("");
  }

  async function startEdit(b: BotInfo) {
    if (loadingSpec) return;
    setLoadingSpec(true);
    try {
      const data = await api<{ bot?: BotInfo; spec?: BotSpec }>(
        "/api/bots/" + encodeURIComponent(b.name),
      );
      const spec = data.spec || {};
      setEditing(b.name);
      setName(b.name);
      setDisplayName(spec.display_name || b.display_name || "");
      setPrompt(spec.prompt || "");
      setModel(spec.model || b.model || "");
      setTools((spec.tools || []).join(", "));
      setSkills((spec.skills || []).join(", "));
      setMcp((spec.mcp_servers || []).join(", "));
      setKbs((spec.knowledge_bases || []).join(", "));
      setConnectors((spec.connectors || []).join(", "));
      window.scrollTo({ top: 0, behavior: "smooth" });
    } catch (e) {
      toast(tr("加载失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setLoadingSpec(false);
    }
  }

  async function save() {
    if (saving) return;
    if (editing === null && !name.trim()) {
      toast(tr("请填写机器人名称"), true);
      return;
    }
    setSaving(true);
    const body = {
      display_name: displayName.trim(),
      prompt,
      model: model.trim(),
      tools: splitList(tools),
      skills: splitList(skills),
      mcp_servers: splitList(mcp),
      knowledge_bases: splitList(kbs),
      connectors: splitList(connectors),
    };
    try {
      if (editing !== null) {
        await api("/api/bots/" + encodeURIComponent(editing), { method: "PATCH", body });
        toast(tr("机器人已更新"));
      } else {
        await api("/api/bots", { method: "POST", body: { ...body, name: name.trim() } });
        toast(tr("机器人已创建"));
      }
      resetForm();
      await load();
      await loadBots(true);
    } catch (e) {
      toast(
        editing !== null
          ? tr("更新失败：{error}", { error: errMsg(e) })
          : tr("创建失败：{error}", { error: errMsg(e) }),
        true,
      );
    } finally {
      setSaving(false);
    }
  }

  async function remove(b: BotInfo) {
    if (pending) return;
    if (
      !(await confirmDialog({
        title: tr("删除机器人"),
        message: tr("删除机器人「{name}」？其配置将被移除，历史会话保留。", { name: b.name }),
        confirmText: tr("删除"),
        danger: true,
      }))
    )
      return;
    setPending("d" + b.name);
    try {
      await api("/api/bots/" + encodeURIComponent(b.name), { method: "DELETE" });
      toast(tr("已删除"));
      if (editing === b.name) resetForm();
      await load();
      await loadBots(true);
    } catch (e) {
      toast(tr("删除失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setPending("");
    }
  }

  function canManage(b: BotInfo): boolean {
    if (!b.dynamic) return false;
    if (isAdmin) return true;
    if (!b.owner_id) return false;
    return !!user && b.owner_id === user.id;
  }

  return (
    <div className="panel">
      <div className="panel-head">
        <h2>{editing !== null ? tr("编辑机器人") : tr("机器人")}</h2>
        <span className="muted">{tr("{n} 个", { n: fmtNum(list.length) })}</span>
      </div>
      <p className="panel-sub">
        {tr("机器人是对话与工具调用的基本单元。这里可以新建、编辑和删除运行时机器人；config.json 中静态配置的机器人在此处只读。")}
      </p>

      <div className="inline-form">
        <div className="field small">
          <label>{tr("名称（小写字母、数字、中划线）")}</label>
          <input
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder="researcher"
            disabled={editing !== null}
          />
        </div>
        <div className="field small">
          <label>{tr("显示名称（可选）")}</label>
          <input
            value={displayName}
            onChange={(e) => setDisplayName(e.target.value)}
            placeholder={tr("研究助手")}
          />
        </div>
        <div className="field small">
          <label>{tr("模型（可选）")}</label>
          <input value={model} onChange={(e) => setModel(e.target.value)} placeholder="deepseek-chat" />
        </div>
        <div className="field small">
          <label>{tr("工具（逗号分隔）")}</label>
          <input
            value={tools}
            onChange={(e) => setTools(e.target.value)}
            placeholder="web_search, workspace_read"
          />
        </div>
        <div className="field small">
          <label>{tr("技能（逗号分隔）")}</label>
          <input value={skills} onChange={(e) => setSkills(e.target.value)} placeholder="release-notes" />
        </div>
        <div className="field small">
          <label>{tr("知识库（逗号分隔）")}</label>
          <input value={kbs} onChange={(e) => setKbs(e.target.value)} placeholder="docs" />
        </div>
        <div className="field small">
          <label>{tr("MCP 服务器（逗号分隔）")}</label>
          <input value={mcp} onChange={(e) => setMcp(e.target.value)} placeholder="filesystem" />
        </div>
        <div className="field small">
          <label>{tr("连接器（逗号分隔）")}</label>
          <input value={connectors} onChange={(e) => setConnectors(e.target.value)} placeholder="github" />
        </div>
        <div className="field" style={{ flexBasis: "100%" }}>
          <label>{tr("系统提示词")}</label>
          <textarea
            value={prompt}
            onChange={(e) => setPrompt(e.target.value)}
            placeholder={tr("你是一位…")}
          />
        </div>
        <button type="button" className="btn" disabled={saving} onClick={() => void save()}>
          {saving ? tr("保存中…") : editing !== null ? tr("保存修改") : tr("创建机器人")}
        </button>
        {editing !== null ? (
          <button type="button" className="btn ghost" onClick={resetForm}>
            {tr("取消编辑")}
          </button>
        ) : null}
      </div>

      {loading ? (
        <div className="loading">{tr("加载中…")}</div>
      ) : list.length ? (
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th>{tr("名称")}</th>
                <th>{tr("模型")}</th>
                <th>{tr("工具")}</th>
                <th>{tr("类型")}</th>
                <th>{tr("操作")}</th>
              </tr>
            </thead>
            <tbody>
              {list.map((b) => (
                <tr key={b.name}>
                  <td>
                    <strong>{b.display_name || b.name}</strong>
                    {b.display_name ? (
                      <span className="muted mono" style={{ marginLeft: 6 }}>
                        {b.name}
                      </span>
                    ) : null}
                    {b.default ? (
                      <span className="badge accent" style={{ marginLeft: 4 }}>
                        {tr("默认")}
                      </span>
                    ) : null}
                  </td>
                  <td className="mono">{b.model || "—"}</td>
                  <td className="mono" style={{ maxWidth: 280, overflowWrap: "anywhere" }}>
                    {(b.tools || []).join(", ") || "—"}
                  </td>
                  <td>
                    {b.dynamic ? (
                      <span className="badge ok">{tr("动态")}</span>
                    ) : (
                      <span className="badge">{tr("配置文件")}</span>
                    )}
                  </td>
                  <td className="nowrap">
                    {canManage(b) ? (
                      <>
                        <button
                          type="button"
                          className="btn ghost sm"
                          disabled={loadingSpec || !!pending}
                          onClick={() => void startEdit(b)}
                        >
                          {tr("编辑")}
                        </button>{" "}
                        <button
                          type="button"
                          className="btn danger sm"
                          disabled={pending === "d" + b.name}
                          onClick={() => void remove(b)}
                        >
                          {pending === "d" + b.name ? tr("处理中…") : tr("删除")}
                        </button>
                      </>
                    ) : (
                      <span className="muted">{b.dynamic ? tr("仅所有者可编辑") : tr("只读")}</span>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <div className="empty">{tr("还没有机器人")}</div>
      )}
    </div>
  );
}
