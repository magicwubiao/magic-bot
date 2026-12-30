import { t as tr } from "../i18n";
import { useCallback, useEffect, useState } from "react";
import { api, errMsg } from "../api";
import { useApp } from "../context";
import { fmtNum, fmtTime } from "../utils";
import { confirmDialog } from "../components/Dialog";

interface Skill {
  id: string | number;
  name: string;
  description?: string;
  content?: string;
  enabled: boolean;
  builtin?: boolean;
  updated_at?: string;
}

export function SkillsPage() {
  const { toast } = useApp();
  const [list, setList] = useState<Skill[]>([]);
  const [name, setName] = useState("");
  const [desc, setDesc] = useState("");
  const [content, setContent] = useState("");
  const [loading, setLoading] = useState(true);

  const load = useCallback(async () => {
    try {
      const data = await api<{ skills?: Skill[] }>("/api/skills");
      setList(data.skills || []);
    } catch (e) {
      toast(tr("加载失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setLoading(false);
    }
  }, [toast]);

  useEffect(() => {
    void load();
  }, [load]);

  async function save() {
    try {
      await api("/api/skills", {
        method: "POST",
        body: { name: name.trim(), description: desc.trim(), content },
      });
      toast(tr("技能已保存"));
      setName("");
      setDesc("");
      setContent("");
      await load();
    } catch (e) {
      toast(tr("保存失败：{error}", { error: errMsg(e) }), true);
    }
  }

  async function toggle(s: Skill) {
    const enabled = !s.enabled;
    try {
      await api("/api/skills/" + s.id, { method: "PATCH", body: { enabled } });
      toast(enabled ? tr("已启用") : tr("已停用"));
      await load();
    } catch (e) {
      toast(tr("操作失败：{error}", { error: errMsg(e) }), true);
    }
  }

  async function remove(s: Skill) {
    if (
      !(await confirmDialog({
        title: tr("删除技能"),
        message: tr("删除这个技能？"),
        confirmText: tr("删除"),
        danger: true,
      }))
    )
      return;
    try {
      await api("/api/skills/" + s.id, { method: "DELETE" });
      toast(tr("已删除"));
      await load();
    } catch (e) {
      toast(tr("删除失败：{error}", { error: errMsg(e) }), true);
    }
  }

  return (
    <div className="panel">
      <div className="panel-head">
        <h2>{tr("技能（Skills）")}</h2>
        <span className="muted">{tr("{n} 个", { n: fmtNum(list.length) })}</span>
      </div>
      <p className="panel-sub">
        {tr("技能是可复用的流程说明。在机器人的 skills 中配置后会被注入系统提示词；机器人也可在对话中用 skill_save 保存新技能。")}</p>
      <div className="inline-form">
        <div className="field small">
          <label>{tr("名称")}</label>
          <input value={name} onChange={(e) => setName(e.target.value)} placeholder="release-notes" />
        </div>
        <div className="field">
          <label>{tr("一句话说明")}</label>
          <input value={desc} onChange={(e) => setDesc(e.target.value)} placeholder={tr("何时使用这个技能")} />
        </div>
        <div className="field" style={{ flexBasis: "100%" }}>
          <label>{tr("步骤 / 规则 / 安全边界（Markdown）")}</label>
          <textarea
            value={content}
            onChange={(e) => setContent(e.target.value)}
            placeholder="1. ..."
          />
        </div>
        <button type="button" className="btn" onClick={() => void save()}>
          {tr("保存技能")}</button>
      </div>
      {loading ? (
        <div className="loading">{tr("加载中…")}</div>
      ) : list.length ? (
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th>{tr("名称")}</th>
                <th>{tr("说明")}</th>
                <th>{tr("状态")}</th>
                <th>{tr("更新时间")}</th>
                <th>{tr("操作")}</th>
              </tr>
            </thead>
            <tbody>
              {list.map((s) => (
                <tr key={s.id}>
                  <td>
                    <strong>{s.name}</strong>
                    {s.builtin ? <span className="badge accent" style={{ marginLeft: 4 }}>{tr("内置")}</span> : null}
                  </td>
                  <td>{s.description || "—"}</td>
                  <td>
                    <span className={"badge " + (s.enabled ? "ok" : "")}>
                      {s.enabled ? tr("启用") : tr("停用")}
                    </span>
                  </td>
                  <td className="nowrap">{fmtTime(s.updated_at)}</td>
                  <td className="nowrap">
                    <button type="button" className="btn ghost sm" onClick={() => void toggle(s)}>
                      {s.enabled ? tr("停用") : tr("启用")}
                    </button>{" "}
                    <button type="button" className="btn danger sm" onClick={() => void remove(s)}>
                      {tr("删除")}</button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <div className="empty">{tr("还没有技能")}</div>
      )}
    </div>
  );
}
