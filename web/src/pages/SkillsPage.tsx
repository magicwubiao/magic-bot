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
  const [saving, setSaving] = useState(false);
  const [pending, setPending] = useState("");
  const [editingId, setEditingId] = useState<string | number | null>(null);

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

  function resetForm() {
    setEditingId(null);
    setName("");
    setDesc("");
    setContent("");
  }

  function startEdit(s: Skill) {
    setEditingId(s.id);
    setName(s.name);
    setDesc(s.description || "");
    setContent(s.content || "");
    window.scrollTo({ top: 0, behavior: "smooth" });
  }

  async function save() {
    if (saving) return;
    if (!name.trim()) {
      toast(tr("请填写技能名称"), true);
      return;
    }
    setSaving(true);
    try {
      if (editingId !== null) {
        await api("/api/skills/" + editingId, {
          method: "PATCH",
          body: { name: name.trim(), description: desc.trim(), content },
        });
        toast(tr("技能已更新"));
      } else {
        await api("/api/skills", {
          method: "POST",
          body: { name: name.trim(), description: desc.trim(), content },
        });
        toast(tr("技能已保存"));
      }
      resetForm();
      await load();
    } catch (e) {
      toast(tr("保存失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setSaving(false);
    }
  }

  async function toggle(s: Skill) {
    if (pending) return;
    const enabled = !s.enabled;
    setPending("t" + s.id);
    try {
      await api("/api/skills/" + s.id, { method: "PATCH", body: { enabled } });
      toast(enabled ? tr("已启用") : tr("已停用"));
      await load();
    } catch (e) {
      toast(tr("操作失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setPending("");
    }
  }

  async function remove(s: Skill) {
    if (pending) return;
    if (
      !(await confirmDialog({
        title: tr("删除技能"),
        message: tr("删除这个技能？"),
        confirmText: tr("删除"),
        danger: true,
      }))
    )
      return;
    setPending("d" + s.id);
    try {
      await api("/api/skills/" + s.id, { method: "DELETE" });
      toast(tr("已删除"));
      if (editingId === s.id) resetForm();
      await load();
    } catch (e) {
      toast(tr("删除失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setPending("");
    }
  }

  return (
    <div className="panel">
      <div className="panel-head">
        <h2>{editingId !== null ? tr("编辑技能") : tr("技能（Skills）")}</h2>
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
        <button type="button" className="btn" disabled={saving} onClick={() => void save()}>
          {saving ? tr("保存中…") : editingId !== null ? tr("保存修改") : tr("保存技能")}</button>
        {editingId !== null ? (
          <button type="button" className="btn ghost" disabled={saving} onClick={resetForm}>
            {tr("取消编辑")}</button>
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
                    <button
                      type="button"
                      className="btn ghost sm"
                      disabled={!!pending}
                      onClick={() => startEdit(s)}
                    >
                      {tr("编辑")}</button>{" "}
                    <button
                      type="button"
                      className="btn ghost sm"
                      disabled={pending === "t" + s.id}
                      onClick={() => void toggle(s)}
                    >
                      {pending === "t" + s.id ? tr("处理中…") : s.enabled ? tr("停用") : tr("启用")}
                    </button>{" "}
                    <button
                      type="button"
                      className="btn danger sm"
                      disabled={pending === "d" + s.id}
                      onClick={() => void remove(s)}
                    >
                      {pending === "d" + s.id ? tr("处理中…") : tr("删除")}</button>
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
