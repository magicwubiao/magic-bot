import { useCallback, useEffect, useState } from "react";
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
        toast("加载目录失败：" + errMsg(e), true);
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
        toast("加载工作区列表失败：" + errMsg(e), true);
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
      toast("打开文件失败：" + errMsg(err), true);
    }
  }

  async function startNew() {
    const rel = await promptDialog({
      title: "新建文件",
      message: "新文件名（可含子目录，例如 notes/todo.md）：",
      label: "文件路径",
      defaultValue: "",
      placeholder: "notes/todo.md",
      confirmText: "新建",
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
      toast("已保存 " + editingPath);
      setIsNew(false);
      await loadDir(bot, path);
    } catch (e) {
      toast("保存失败：" + errMsg(e), true);
    } finally {
      setSaving(false);
    }
  }

  async function removeEntry(e: Entry) {
    const tip = e.dir ? "删除目录 " + e.path + " 及其中所有文件？" : "删除文件 " + e.path + "？";
    if (
      !(await confirmDialog({
        title: e.dir ? "删除目录" : "删除文件",
        message: tip,
        confirmText: "删除",
        danger: true,
      }))
    )
      return;
    try {
      await api(
        "/api/workspaces/" +
          encodeURIComponent(bot) +
          "/files/" +
          encPath(e.path) +
          (e.dir ? "?recursive=1" : ""),
        { method: "DELETE" },
      );
      toast("已删除");
      if (editingPath === e.path) {
        setEditingPath(null);
      }
      await loadDir(bot, path);
    } catch (err) {
      toast("删除失败：" + errMsg(err), true);
    }
  }

  function download(e: Entry) {
    const url =
      "/api/workspaces/" + encodeURIComponent(bot) + "/files/" + encPath(e.path) + "?download=1";
    window.open(url, "_blank", "noopener");
  }

  if (loading) return <div className="loading">加载中…</div>;

  return (
    <>
      <div className="panel">
        <div className="panel-head">
          <h2>工作区文件</h2>
          <span className="muted">每个机器人独立持久化目录</span>
        </div>
        {spaces.length === 0 ? (
          <div className="empty">还没有可用的工作区（请先在配置中启用机器人）</div>
        ) : (
          <>
            <div className="inline-form" style={{ alignItems: "flex-end" }}>
              <div className="field small">
                <label>机器人</label>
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
                      {w.default ? "（默认）" : ""}
                    </option>
                  ))}
                </select>
              </div>
              <div className="field" style={{ flex: 1 }}>
                <label>当前目录</label>
                <input value={"/" + path} readOnly className="mono" />
              </div>
              <button
                type="button"
                className="btn ghost"
                disabled={!path}
                onClick={() => setPath(parentOf(path))}
              >
                上级目录
              </button>
              <button type="button" className="btn ghost" disabled={busy} onClick={() => void loadDir(bot, path)}>
                刷新
              </button>
              <button type="button" className="btn" onClick={() => void startNew()}>
                新建文件
              </button>
            </div>
            {busy ? (
              <div className="loading">读取中…</div>
            ) : entries.length ? (
              <div className="table-wrap">
                <table>
                  <thead>
                    <tr>
                      <th>名称</th>
                      <th>类型</th>
                      <th>大小</th>
                      <th>修改时间</th>
                      <th>操作</th>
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
                        <td>{e.dir ? "目录" : "文件"}</td>
                        <td>{e.dir ? "—" : fmtBytes(e.size)}</td>
                        <td>{fmtTime(e.modified)}</td>
                        <td className="nowrap">
                          {!e.dir ? (
                            <button type="button" className="btn ghost sm" onClick={() => download(e)}>
                              下载
                            </button>
                          ) : null}{" "}
                          <button type="button" className="btn danger sm" onClick={() => void removeEntry(e)}>
                            删除
                          </button>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            ) : (
              <div className="empty">目录为空</div>
            )}
          </>
        )}
      </div>

      {editingPath !== null ? (
        <div className="panel" style={{ marginTop: 16 }}>
          <div className="panel-head">
            <h2>{isNew ? "新建文件" : "编辑文件"}：{editingPath}</h2>
            <button type="button" className="btn ghost sm" onClick={() => setEditingPath(null)}>
              关闭
            </button>
          </div>
          <div className="field">
            <label>内容（文本，最大 2 MB）</label>
            <textarea
              rows={16}
              value={content}
              onChange={(e) => setContent(e.target.value)}
              style={{ fontFamily: "ui-monospace, SFMono-Regular, Menlo, monospace" }}
            />
          </div>
          <button type="button" className="btn" disabled={saving} onClick={() => void save()}>
            {saving ? "保存中…" : "保存"}
          </button>
        </div>
      ) : null}
    </>
  );
}
