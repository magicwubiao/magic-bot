import { t as tr } from "../i18n";
import { useCallback, useEffect, useState } from "react";
import { api, errMsg } from "../api";
import { useApp } from "../context";
import { fmtNum } from "../utils";
import { confirmDialog, promptDialog } from "../components/Dialog";

interface Template {
  id: string | number;
  owner_id?: number;
  name: string;
  category?: string;
  description?: string;
  author?: string;
  prompt?: string;
  spec?: string;
  public?: boolean;
  installs?: number;
}

function splitList(v: string): string[] {
  return v
    .split(/[,，\s]+/)
    .map((s) => s.trim())
    .filter(Boolean);
}

export function TemplatesPage() {
  const { toast, loadBots, isAdmin, user } = useApp();
  const [list, setList] = useState<Template[]>([]);
  const [categories, setCategories] = useState<string[]>([]);
  const [loading, setLoading] = useState(true);

  const [q, setQ] = useState("");
  const [categoryFilter, setCategoryFilter] = useState("");
  const [mineOnly, setMineOnly] = useState(false);
  const [sort, setSort] = useState("installs");

  const [editingId, setEditingId] = useState<string | number | null>(null);
  const [name, setName] = useState("");
  const [category, setCategory] = useState("");
  const [description, setDescription] = useState("");
  const [prompt, setPrompt] = useState("");
  const [model, setModel] = useState("");
  const [tools, setTools] = useState("");
  const [isPublic, setIsPublic] = useState(true);
  const [saving, setSaving] = useState(false);
  const [pending, setPending] = useState("");

  const load = useCallback(async () => {
    try {
      const params = new URLSearchParams();
      if (q.trim()) params.set("q", q.trim());
      if (categoryFilter) params.set("category", categoryFilter);
      if (mineOnly) params.set("mine", "1");
      if (sort) params.set("sort", sort);
      const qs = params.toString();
      const data = await api<{ templates?: Template[]; categories?: string[] }>(
        "/api/templates" + (qs ? "?" + qs : ""),
      );
      setList(data.templates || []);
      setCategories(data.categories || []);
    } catch (e) {
      toast(tr("加载失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setLoading(false);
    }
  }, [toast, q, categoryFilter, mineOnly, sort]);

  useEffect(() => {
    void load();
  }, [load]);

  function resetForm() {
    setEditingId(null);
    setName("");
    setCategory("");
    setDescription("");
    setPrompt("");
    setModel("");
    setTools("");
    setIsPublic(true);
  }

  function startEdit(t: Template) {
    setEditingId(t.id);
    setName(t.name || "");
    setCategory(t.category || "");
    setDescription(t.description || "");
    setPrompt(t.prompt || "");
    setIsPublic(t.public !== false);
    let model = "";
    let tools = "";
    try {
      const spec = JSON.parse(t.spec || "{}");
      model = spec.model || "";
      tools = Array.isArray(spec.tools) ? spec.tools.join(", ") : "";
    } catch {
      /* ignore malformed spec */
    }
    setModel(model);
    setTools(tools);
    window.scrollTo({ top: 0, behavior: "smooth" });
  }

  async function save() {
    if (saving) return;
    if (!name.trim() || !prompt.trim()) {
      toast(tr("名称和系统提示词不能为空"), true);
      return;
    }
    setSaving(true);
    const body = {
      name: name.trim(),
      category: category.trim(),
      description: description.trim(),
      prompt,
      model: model.trim(),
      tools: splitList(tools),
      public: isPublic,
    };
    try {
      if (editingId !== null) {
        await api("/api/templates/" + editingId, { method: "PATCH", body });
        toast(tr("模板已更新"));
      } else {
        await api("/api/templates", { method: "POST", body });
        toast(tr("模板已发布"));
      }
      resetForm();
      await load();
    } catch (e) {
      toast(
        editingId !== null
          ? tr("更新失败：{error}", { error: errMsg(e) })
          : tr("发布失败：{error}", { error: errMsg(e) }),
        true,
      );
    } finally {
      setSaving(false);
    }
  }

  async function install(t: Template) {
    if (pending) return;
    const botName = await promptDialog({
      title: tr("安装模板"),
      message: tr("新机器人的名称（小写字母、数字、中划线）："),
      label: tr("机器人名称"),
      defaultValue: t.name,
      placeholder: "my-bot",
      confirmText: tr("安装"),
      required: true,
    });
    if (botName === null) return;
    const trimmed = botName.trim();
    if (!trimmed) return;
    setPending("i" + t.id);
    try {
      const d = await api<{ bot?: string }>("/api/templates/" + t.id + "/install", {
        method: "POST",
        body: { name: trimmed },
      });
      toast(tr("已安装机器人 {name}", { name: (d && d.bot) || trimmed }));
      await loadBots(true);
      await load();
    } catch (e) {
      toast(tr("安装失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setPending("");
    }
  }

  async function remove(t: Template) {
    if (pending) return;
    if (
      !(await confirmDialog({
        title: tr("删除模板"),
        message: tr("删除模板「{name}」？", { name: t.name }),
        confirmText: tr("删除"),
        danger: true,
      }))
    )
      return;
    setPending("r" + t.id);
    try {
      await api("/api/templates/" + t.id, { method: "DELETE" });
      toast(tr("已删除"));
      if (editingId === t.id) resetForm();
      await load();
    } catch (e) {
      toast(tr("删除失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setPending("");
    }
  }

  function canManage(t: Template): boolean {
    if (isAdmin) return true;
    if (t.owner_id === 0) return false;
    return !!user && t.owner_id === user.id;
  }

  return (
    <div className="panel">
      <div className="panel-head">
        <h2>{editingId !== null ? tr("编辑模板") : tr("模板市场")}</h2>
        <span className="muted">{tr("{n} 个模板", { n: fmtNum(list.length) })}</span>
      </div>
      <p className="panel-sub">
        {tr("模板包含系统提示词、工具、模型等配置；安装后会创建一个运行时机器人并持久化，重启后仍然存在。")}</p>

      <div className="inline-form">
        <div className="field" style={{ flex: 1 }}>
          <label>{tr("搜索模板")}</label>
          <input
            value={q}
            onChange={(e) => setQ(e.target.value)}
            placeholder={tr("按名称、描述、分类、提示词搜索…")}
          />
        </div>
        <div className="field small">
          <label>{tr("分类")}</label>
          <select value={categoryFilter} onChange={(e) => setCategoryFilter(e.target.value)}>
            <option value="">{tr("全部")}</option>
            {categories.map((c) => (
              <option key={c} value={c}>
                {c}
              </option>
            ))}
          </select>
        </div>
        <div className="field small">
          <label>{tr("排序")}</label>
          <select value={sort} onChange={(e) => setSort(e.target.value)}>
            <option value="installs">{tr("按安装量")}</option>
            <option value="newest">{tr("最新发布")}</option>
            <option value="name">{tr("按名称")}</option>
          </select>
        </div>
        <div className="field small" style={{ justifyContent: "flex-end" }}>
          <label style={{ visibility: "hidden" }}>{tr("筛选")}</label>
          <label style={{ display: "flex", alignItems: "center", gap: 6, fontWeight: 400 }}>
            <input
              type="checkbox"
              checked={mineOnly}
              onChange={(e) => setMineOnly(e.target.checked)}
              style={{ width: "auto" }}
            />
            {tr("只看我创建的")}</label>
        </div>
      </div>

      <div className="inline-form" style={{ borderTop: "1px solid var(--border, #e5e7eb)", paddingTop: 12 }}>
        <div className="field small">
          <label>{tr("名称")}</label>
          <input value={name} onChange={(e) => setName(e.target.value)} placeholder="researcher" />
        </div>
        <div className="field small">
          <label>{tr("分类")}</label>
          <input value={category} onChange={(e) => setCategory(e.target.value)} placeholder="research" />
        </div>
        <div className="field">
          <label>{tr("说明")}</label>
          <input
            value={description}
            onChange={(e) => setDescription(e.target.value)}
            placeholder={tr("一句话介绍")}
          />
        </div>
        <div className="field small">
          <label>{tr("模型（可选）")}</label>
          <input value={model} onChange={(e) => setModel(e.target.value)} placeholder="gpt-4o-mini" />
        </div>
        <div className="field small">
          <label>{tr("工具（逗号分隔）")}</label>
          <input
            value={tools}
            onChange={(e) => setTools(e.target.value)}
            placeholder="web_search, workspace_read"
          />
        </div>
        <div className="field" style={{ flexBasis: "100%" }}>
          <label>{tr("系统提示词")}</label>
          <textarea
            value={prompt}
            onChange={(e) => setPrompt(e.target.value)}
            placeholder={tr("你是一位…")}
          />
        </div>
        <div className="field small" style={{ justifyContent: "flex-end" }}>
          <label style={{ visibility: "hidden" }}>{tr("可见性")}</label>
          <label style={{ display: "flex", alignItems: "center", gap: 6, fontWeight: 400 }}>
            <input
              type="checkbox"
              checked={isPublic}
              onChange={(e) => setIsPublic(e.target.checked)}
              style={{ width: "auto" }}
            />
            {tr("公开到市场")}</label>
        </div>
        <button type="button" className="btn" disabled={saving} onClick={() => void save()}>
          {saving ? tr("保存中…") : editingId !== null ? tr("保存修改") : tr("发布模板")}
        </button>
        {editingId !== null ? (
          <button type="button" className="btn ghost" onClick={resetForm}>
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
                <th>{tr("分类")}</th>
                <th>{tr("说明")}</th>
                <th>{tr("作者")}</th>
                <th>{tr("安装次数")}</th>
                <th>{tr("操作")}</th>
              </tr>
            </thead>
            <tbody>
              {list.map((t) => (
                <tr key={t.id}>
                  <td>
                    <strong>{t.name}</strong>
                    {t.public ? (
                      <span className="badge accent" style={{ marginLeft: 4 }}>
                        {tr("公开")}</span>
                    ) : (
                      <span className="badge" style={{ marginLeft: 4 }}>
                        {tr("私有")}</span>
                    )}
                  </td>
                  <td>{t.category || "—"}</td>
                  <td>{t.description || "—"}</td>
                  <td className="mono">{t.author || "—"}</td>
                  <td>{fmtNum(t.installs)}</td>
                  <td className="nowrap">
                    <button
                      type="button"
                      className="btn sm"
                      disabled={pending === "i" + t.id}
                      onClick={() => void install(t)}
                    >
                      {pending === "i" + t.id ? tr("处理中…") : tr("安装为机器人")}</button>{" "}
                    {canManage(t) ? (
                      <>
                        <button
                          type="button"
                          className="btn ghost sm"
                          disabled={!!pending}
                          onClick={() => startEdit(t)}
                        >
                          {tr("编辑")}</button>{" "}
                        <button
                          type="button"
                          className="btn danger sm"
                          disabled={pending === "r" + t.id}
                          onClick={() => void remove(t)}
                        >
                          {pending === "r" + t.id ? tr("处理中…") : tr("删除")}</button>
                      </>
                    ) : null}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <div className="empty">{q || categoryFilter || mineOnly ? tr("没有匹配的模板") : tr("还没有模板")}</div>
      )}
    </div>
  );
}
