import { t as tr } from "../i18n";
import { useCallback, useEffect, useRef, useState } from "react";
import { api, errMsg } from "../api";
import { useApp } from "../context";
import { fmtBytes, fmtTime } from "../utils";
import { confirmDialog, promptDialog } from "../components/Dialog";

interface WorkspaceInfo {
  bot: string;
  model?: string;
  default?: boolean;
}

interface Entry {
  name: string;
  path: string;
  dir: boolean;
  size: number;
  modified?: string;
}

function encPath(p: string): string {
  return p
    .split("/")
    .filter(Boolean)
    .map(encodeURIComponent)
    .join("/");
}

function parentOf(p: string): string {
  const parts = p.split("/").filter(Boolean);
  parts.pop();
  return parts.join("/");
}

export function WorkspacePage() {
  const { toast } = useApp();
  const [spaces, setSpaces] = useState<WorkspaceInfo[]>([]);
  const [bot, setBot] = useState("");
  const [path, setPath] = useState("");
  const [entries, setEntries] = useState<Entry[]>([]);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);

  const [editingPath, setEditingPath] = useState<string | null>(null);
  const [isNew, setIsNew] = useState(false);
  const [content, setContent] = useState("");
  const [saving, setSaving] = useState(false);
  const [removing, setRemoving] = useState("");
  const [uploading, setUploading] = useState(false);
  const uploadRef = useRef<HTMLInputElement | null>(null);

  const loadDir = useCallback(
    async (b: string, dir: string) => {
      if (!b) return;
      setBusy(true);
      try {
        const data = await api<{ entries?: Entry[] }>(
          "/api/workspaces/" + encodeURIComponent(b) + "/files?path=" + encodeURIComponent(dir),
        );
        setEntries(data.entries || []);
      } catch (e) {
        toast(tr("加载目录失败：{error}", { error: errMsg(e) }), true);
        setEntries([]);
      } finally {
        setBusy(false);
      }
    },
    [toast],
  );

  useEffect(() => {
    let alive = true;
    api<{ workspaces?: WorkspaceInfo[] }>("/api/workspaces")
      .then((data) => {
        if (!alive) return;
        const list = data.workspaces || [];
        setSpaces(list);
        const preferred = list.find((w) => w.default) || list[0];
        if (preferred) {
          setBot(preferred.bot);
          setPath("");
        }
      })
      .catch((e) => {
        if (!alive) return;
        toast(tr("加载工作区列表失败：{error}", { error: errMsg(e) }), true);
      })
      .finally(() => {
        if (alive) setLoading(false);
      });
    return () => {
      alive = false;
    };
  }, [toast]);

  useEffect(() => {
    if (bot) void loadDir(bot, path);
  }, [bot, path, loadDir]);

  async function openEntry(e: Entry) {
    if (e.dir) {
      setPath(e.path);
      return;
    }
    const url = "/api/workspaces/" + encodeURIComponent(bot) + "/files/" + encPath(e.path);
    try {
      const res = await fetch(url, { credentials: "same-origin" });
      if (!res.ok) {
        const data = await res.json().catch(() => null);
        throw new Error((data && (data.error || data.message)) || "HTTP " + res.status);
      }
      const ct = res.headers.get("Content-Type") || "";
      if (!ct.startsWith("text/")) {
        window.open(url + "?download=1", "_blank", "noopener");
        return;
      }
      const text = await res.text();
      setEditingPath(e.path);
      setIsNew(false);
      setContent(text);
    } catch (err) {
      toast(tr("打开文件失败：{error}", { error: errMsg(err) }), true);
    }
  }

  async function startNew() {
    const rel = await promptDialog({
      title: tr("新建文件"),
      message: tr("新文件名（可含子目录，例如 notes/todo.md）："),
      label: tr("文件路径"),
      defaultValue: "",
      placeholder: "notes/todo.md",
      confirmText: tr("新建"),
      required: true,
    });
    if (rel === null) return;
    const trimmed = rel.trim().replace(/^\/+/, "");
    if (!trimmed) return;
    const full = path ? path + "/" + trimmed : trimmed;
    setEditingPath(full);
    setIsNew(true);
    setContent("");
  }

  async function uploadFiles(files: FileList | null) {
    if (!files || !files.length || uploading) return;
    const list = Array.from(files);
    setUploading(true);
    try {
      for (const f of list) {
        const rel = path ? path + "/" + f.name : f.name;
        const res = await fetch(
          "/api/workspaces/" + encodeURIComponent(bot) + "/files?path=" + encodeURIComponent(rel),
          { method: "POST", credentials: "same-origin", body: f },
        );
        if (!res.ok) {
          const data = await res.json().catch(() => null);
          throw new Error((data && (data.error || data.message)) || "HTTP " + res.status);
        }
      }
      toast(tr("已上传 {n} 个文件", { n: list.length }));
      await loadDir(bot, path);
    } catch (e) {
      toast(tr("上传失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setUploading(false);
      if (uploadRef.current) uploadRef.current.value = "";
    }
  }

  async function newDir() {
    const rel = await promptDialog({
      title: tr("新建目录"),
      message: tr("目录名（可含子目录，例如 notes/2026）："),
      label: tr("目录路径"),
      defaultValue: "",
      placeholder: "notes",
      confirmText: tr("新建"),
      required: true,
    });
    if (rel === null) return;
    const trimmed = rel.trim().replace(/^\/+|\/+$/g, "");
    if (!trimmed) return;
    const full = path ? path + "/" + trimmed : trimmed;
    try {
      await api("/api/workspaces/" + encodeURIComponent(bot) + "/dirs", {
        method: "POST",
        body: { path: full },
      });
      toast(tr("目录已创建"));
      await loadDir(bot, path);
    } catch (e) {
      toast(tr("创建失败：{error}", { error: errMsg(e) }), true);
    }
  }

  async function renameEntry(e: Entry) {
    const raw = await promptDialog({
      title: tr("重命名"),
      message: tr("输入新的路径（可移动到其他目录）："),
      label: tr("路径"),
      defaultValue: e.path,
      confirmText: tr("保存"),
      required: true,
    });
    if (raw === null) return;
    const to = raw.trim().replace(/^\/+|\/+$/g, "");
    if (!to || to === e.path) return;
    try {
      await api("/api/workspaces/" + encodeURIComponent(bot) + "/rename", {
        method: "POST",
        body: { from: e.path, to },
      });
      toast(tr("已重命名"));
      if (editingPath === e.path) setEditingPath(to);
      await loadDir(bot, path);
    } catch (err) {
      toast(tr("重命名失败：{error}", { error: errMsg(err) }), true);
    }
  }

  async function save() {
    if (!editingPath) return;
    setSaving(true);
    try {
      if (isNew) {
        await api("/api/workspaces/" + encodeURIComponent(bot) + "/files", {
          method: "POST",
          body: { path: editingPath, content },
        });
      } else {
        await api("/api/workspaces/" + encodeURIComponent(bot) + "/files/" + encPath(editingPath), {
          method: "PUT",
          body: { content },
        });
      }
      toast(tr("已保存 {editingPath}", { editingPath: editingPath }));
      setIsNew(false);
      await loadDir(bot, path);
    } catch (e) {
      toast(tr("保存失败：{error}", { error: errMsg(e) }), true);
    } finally {
      setSaving(false);
    }
  }

  async function removeEntry(e: Entry) {
    if (removing) return;
    const tip = e.dir ? tr("删除目录 {path} 及其中所有文件？", { path: e.path }) : tr("删除文件 {path}？", { path: e.path });
    if (
      !(await confirmDialog({
        title: e.dir ? tr("删除目录") : tr("删除文件"),
        message: tip,
        confirmText: tr("删除"),
        danger: true,
      }))
    )
      return;
    setRemoving(e.path);
    try {
      await api(
        "/api/workspaces/" +
          encodeURIComponent(bot) +
          "/files/" +
          encPath(e.path) +
          (e.dir ? "?recursive=1" : ""),
        { method: "DELETE" },
      );
      toast(tr("已删除"));
      if (editingPath === e.path) {
        setEditingPath(null);
      }
      await loadDir(bot, path);
    } catch (err) {
      toast(tr("删除失败：{error}", { error: errMsg(err) }), true);
    } finally {
      setRemoving("");
    }
  }

  function download(e: Entry) {
    const url =
      "/api/workspaces/" + encodeURIComponent(bot) + "/files/" + encPath(e.path) + "?download=1";
    window.open(url, "_blank", "noopener");
  }

  if (loading) return <div className="loading">{tr("加载中…")}</div>;

  return (
    <>
      <div className="panel">
        <div className="panel-head">
          <h2>{tr("工作区文件")}</h2>
          <span className="muted">{tr("每个机器人独立持久化目录")}</span>
        </div>
        {spaces.length === 0 ? (
          <div className="empty">{tr("还没有可用的工作区（请先在配置中启用机器人）")}</div>
        ) : (
          <>
            <div className="inline-form" style={{ alignItems: "flex-end" }}>
              <div className="field small">
                <label>{tr("机器人")}</label>
                <select
                  value={bot}
                  onChange={(e) => {
                    setBot(e.target.value);
                    setPath("");
                    setEditingPath(null);
                  }}
                >
                  {spaces.map((w) => (
                    <option key={w.bot} value={w.bot}>
                      {w.bot}
                      {w.default ? tr("（默认）") : ""}
                    </option>
                  ))}
                </select>
              </div>
              <div className="field" style={{ flex: 1 }}>
                <label>{tr("当前目录")}</label>
                <input value={"/" + path} readOnly className="mono" />
              </div>
              <button
                type="button"
                className="btn ghost"
                disabled={!path}
                onClick={() => setPath(parentOf(path))}
              >
                {tr("上级目录")}</button>
              <button type="button" className="btn ghost" disabled={busy} onClick={() => void loadDir(bot, path)}>
                {tr("刷新")}</button>
              <button type="button" className="btn ghost" onClick={() => void newDir()}>
                {tr("新建目录")}</button>
              <button type="button" className="btn ghost" disabled={uploading} onClick={() => uploadRef.current?.click()}>
                {uploading ? tr("上传中…") : tr("上传文件")}
              </button>
              <input
                ref={uploadRef}
                type="file"
                multiple
                style={{ display: "none" }}
                onChange={(e) => void uploadFiles(e.target.files)}
              />
              <button type="button" className="btn" onClick={() => void startNew()}>
                {tr("新建文件")}</button>
            </div>
            {busy ? (
              <div className="loading">{tr("读取中…")}</div>
            ) : entries.length ? (
              <div className="table-wrap">
                <table>
                  <thead>
                    <tr>
                      <th>{tr("名称")}</th>
                      <th>{tr("类型")}</th>
                      <th>{tr("大小")}</th>
                      <th>{tr("修改时间")}</th>
                      <th>{tr("操作")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {entries.map((e) => (
                      <tr key={e.path}>
                        <td>
                          {e.dir ? (
                            <button type="button" className="link-btn" onClick={() => setPath(e.path)}>
                              📁 {e.name}
                            </button>
                          ) : (
                            <button type="button" className="link-btn" onClick={() => void openEntry(e)}>
                              📄 {e.name}
                            </button>
                          )}
                        </td>
                        <td>{e.dir ? tr("目录") : tr("文件")}</td>
                        <td>{e.dir ? "—" : fmtBytes(e.size)}</td>
                        <td>{fmtTime(e.modified)}</td>
                        <td className="nowrap">
                          {!e.dir ? (
                            <button type="button" className="btn ghost sm" onClick={() => download(e)}>
                              {tr("下载")}</button>
                          ) : null}{" "}
                          <button
                            type="button"
                            className="btn ghost sm"
                            disabled={!!removing}
                            onClick={() => void renameEntry(e)}
                          >
                            {tr("重命名")}</button>{" "}
                          <button
                            type="button"
                            className="btn danger sm"
                            disabled={removing === e.path}
                            onClick={() => void removeEntry(e)}
                          >
                            {removing === e.path ? tr("处理中…") : tr("删除")}</button>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            ) : (
              <div className="empty">{tr("目录为空")}</div>
            )}
          </>
        )}
      </div>

      {editingPath !== null ? (
        <div className="panel" style={{ marginTop: 16 }}>
          <div className="panel-head">
            <h2>{tr(isNew ? "新建文件：{path}" : "编辑文件：{path}", { path: editingPath })}</h2>
            <button type="button" className="btn ghost sm" onClick={() => setEditingPath(null)}>
              {tr("关闭")}</button>
          </div>
          <div className="field">
            <label>{tr("内容（文本，最大 2 MB）")}</label>
            <textarea
              rows={16}
              value={content}
              onChange={(e) => setContent(e.target.value)}
              style={{ fontFamily: "ui-monospace, SFMono-Regular, Menlo, monospace" }}
            />
          </div>
          <button type="button" className="btn" disabled={saving} onClick={() => void save()}>
            {saving ? tr("保存中…") : tr("保存")}
          </button>
        </div>
      ) : null}
    </>
  );
}
