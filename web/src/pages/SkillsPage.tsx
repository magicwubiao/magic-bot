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
      toast("加载失败：" + errMsg(e), true);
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
      toast("技能已保存");
      setName("");
      setDesc("");
      setContent("");
      await load();
    } catch (e) {
      toast("保存失败：" + errMsg(e), true);
    }
  }

  async function toggle(s: Skill) {
    const enabled = !s.enabled;
    try {
      await api("/api/skills/" + s.id, { method: "PATCH", body: { enabled } });
      toast(enabled ? "已启用" : "已停用");
      await load();
    } catch (e) {
      toast("操作失败：" + errMsg(e), true);
    }
  }

  async function remove(s: Skill) {
    if (
      !(await confirmDialog({
        title: "删除技能",
        message: "删除这个技能？",
        confirmText: "删除",
        danger: true,
      }))
    )
      return;
    try {
      await api("/api/skills/" + s.id, { method: "DELETE" });
      toast("已删除");
      await load();
    } catch (e) {
      toast("删除失败：" + errMsg(e), true);
    }
  }

  return (
    <div className="panel">
      <div className="panel-head">
        <h2>技能（Skills）</h2>
        <span className="muted">{fmtNum(list.length)} 个</span>
      </div>
      <p className="panel-sub">
        技能是可复用的流程说明。在机器人的 skills 中配置后会被注入系统提示词；机器人也可在对话中用
        skill_save 保存新技能。
      </p>
      <div className="inline-form">
        <div className="field small">
          <label>名称</label>
          <input value={name} onChange={(e) => setName(e.target.value)} placeholder="release-notes" />
        </div>
        <div className="field">
          <label>一句话说明</label>
          <input value={desc} onChange={(e) => setDesc(e.target.value)} placeholder="何时使用这个技能" />
        </div>
        <div className="field" style={{ flexBasis: "100%" }}>
          <label>步骤 / 规则 / 安全边界（Markdown）</label>
          <textarea
            value={content}
            onChange={(e) => setContent(e.target.value)}
            placeholder="1. ..."
          />
        </div>
        <button type="button" className="btn" onClick={() => void save()}>
          保存技能
        </button>
      </div>
      {loading ? (
        <div className="loading">加载中…</div>
      ) : list.length ? (
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th>名称</th>
                <th>说明</th>
                <th>状态</th>
                <th>更新时间</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              {list.map((s) => (
                <tr key={s.id}>
                  <td>
                    <strong>{s.name}</strong>
                    {s.builtin ? <span className="badge accent" style={{ marginLeft: 4 }}>内置</span> : null}
                  </td>
                  <td>{s.description || "—"}</td>
                  <td>
                    <span className={"badge " + (s.enabled ? "ok" : "")}>
                      {s.enabled ? "启用" : "停用"}
                    </span>
                  </td>
                  <td className="nowrap">{fmtTime(s.updated_at)}</td>
                  <td className="nowrap">
                    <button type="button" className="btn ghost sm" onClick={() => void toggle(s)}>
                      {s.enabled ? "停用" : "启用"}
                    </button>{" "}
                    <button type="button" className="btn danger sm" onClick={() => void remove(s)}>
                      删除
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <div className="empty">还没有技能</div>
      )}
    </div>
  );
}
