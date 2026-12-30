import { useCallback, useEffect, useState } from "react";
import type { ChangeEvent } from "react";
import { api, errMsg } from "../api";
import { useApp } from "../context";
import { fmtBytes, fmtNum, fmtTime } from "../utils";
import { confirmDialog } from "../components/Dialog";

interface KB {
  id: number;
  name: string;
  description?: string;
  documents?: number;
  chunks?: number;
  embedding_model?: string;
}

interface KBDoc {
  id: number;
  title: string;
  chunks?: number;
  size?: number;
  status?: string;
  error?: string;
  created_at?: string;
}

interface Hit {
  title: string;
  chunk?: string | number;
  score?: number;
  mode?: string;
  content: string;
}

export function KBPage() {
  const { toast } = useApp();
  const [list, setList] = useState<KB[]>([]);
  const [currentId, setCurrentId] = useState<number | null>(null);
  const [current, setCurrent] = useState<{ kb: KB; docs: KBDoc[] } | null>(null);
  const [hits, setHits] = useState<Hit[] | null>(null);
  const [kbName, setKbName] = useState("");
  const [kbDesc, setKbDesc] = useState("");
  const [docTitle, setDocTitle] = useState("");
  const [docContent, setDocContent] = useState("");
  const [query, setQuery] = useState("");
  const [searching, setSearching] = useState(false);
  const [uploadNote, setUploadNote] = useState("");

  const loadList = useCallback(async () => {
    try {
      const data = await api<{ knowledge_bases?: KB[] }>("/api/kb");
      setList(data.knowledge_bases || []);
    } catch (e) {
      toast("加载知识库失败：" + errMsg(e), true);
    }
  }, [toast]);

  const loadDetail = useCallback(
    async (id: number) => {
      try {
        const data = await api<{ knowledge_base: KB; documents?: KBDoc[] }>("/api/kb/" + id);
        setCurrent({ kb: data.knowledge_base, docs: data.documents || [] });
      } catch (e) {
        toast("加载知识库详情失败：" + errMsg(e), true);
      }
    },
    [toast],
  );

  useEffect(() => {
    void loadList();
  }, [loadList]);

  useEffect(() => {
    if (currentId === null) {
      setCurrent(null);
      return;
    }
    setHits(null);
    void loadDetail(currentId);
  }, [currentId, loadDetail]);

  async function createKB() {
    const name = kbName.trim();
    if (!name) {
      toast("请填写知识库名称", true);
      return;
    }
    try {
      const data = await api<{ knowledge_base?: KB }>("/api/kb", {
        method: "POST",
        body: { name, description: kbDesc.trim() },
      });
      setKbName("");
      setKbDesc("");
      toast("知识库已创建");
      await loadList();
      if (data.knowledge_base) setCurrentId(data.knowledge_base.id);
    } catch (e) {
      toast("创建失败：" + errMsg(e), true);
    }
  }

  async function deleteKB() {
    if (!current) return;
    if (
      !(await confirmDialog({
        title: "删除知识库",
        message: `确定删除知识库「${current.kb.name}」及其全部文档？`,
        confirmText: "删除",
        danger: true,
      }))
    )
      return;
    try {
      await api("/api/kb/" + current.kb.id, { method: "DELETE" });
      setCurrentId(null);
      setCurrent(null);
      toast("知识库已删除");
      await loadList();
    } catch (e) {
      toast("删除失败：" + errMsg(e), true);
    }
  }

  async function addDoc(title: string, content: string) {
    if (!current) return;
    if (!content.trim()) {
      toast("请填写文档内容", true);
      return;
    }
    try {
      await api("/api/kb/" + current.kb.id + "/documents", {
        method: "POST",
        body: { title: title || "未命名文档", content, mime: "text/plain" },
      });
      toast("文档已入库");
      setDocTitle("");
      setDocContent("");
      await loadDetail(current.kb.id);
      await loadList();
    } catch (e) {
      toast("入库失败：" + errMsg(e), true);
    }
  }

  async function onFile(ev: ChangeEvent<HTMLInputElement>) {
    const file = ev.target.files && ev.target.files[0];
    ev.target.value = "";
    if (!file || !current) return;
    if (file.size > 4 * 1024 * 1024) {
      toast("文件超过 4 MiB 限制", true);
      return;
    }
    setUploadNote("正在读取并上传 " + file.name + " …");
    try {
      const text = await file.text();
      await addDoc(file.name, text);
    } catch (e) {
      toast("读取文件失败：" + errMsg(e), true);
    } finally {
      setUploadNote("");
    }
  }

  async function deleteDoc(doc: KBDoc) {
    if (!current) return;
    if (
      !(await confirmDialog({
        title: "删除文档",
        message: "删除该文档及其索引？",
        confirmText: "删除",
        danger: true,
      }))
    )
      return;
    try {
      await api("/api/kb/" + current.kb.id + "/documents/" + doc.id, { method: "DELETE" });
      toast("文档已删除");
      await loadDetail(current.kb.id);
      await loadList();
    } catch (e) {
      toast("删除失败：" + errMsg(e), true);
    }
  }

  async function search() {
    if (!current) return;
    const q = query.trim();
    if (!q) {
      toast("请输入检索内容", true);
      return;
    }
    setSearching(true);
    try {
      const data = await api<{ hits?: Hit[] }>("/api/kb/" + current.kb.id + "/search", {
        method: "POST",
        body: { query: q, top_k: 5 },
      });
      setHits(data.hits || []);
    } catch (e) {
      toast("检索失败：" + errMsg(e), true);
    } finally {
      setSearching(false);
    }
  }

  return (
    <div className="split">
      <div className="panel">
        <div className="panel-head">
          <h2>知识库</h2>
        </div>
        <div className="inline-form" style={{ marginBottom: 12 }}>
          <div className="field">
            <label>名称</label>
            <input
              value={kbName}
              maxLength={64}
              placeholder="docs"
              onChange={(e) => setKbName(e.target.value)}
            />
          </div>
        </div>
        <div className="inline-form" style={{ marginBottom: 12 }}>
          <div className="field">
            <label>描述</label>
            <input
              value={kbDesc}
              maxLength={500}
              placeholder="可选"
              onChange={(e) => setKbDesc(e.target.value)}
            />
          </div>
          <button type="button" className="btn" onClick={() => void createKB()}>
            创建
          </button>
        </div>
        <div>
          {list.length ? (
            list.map((k) => (
              <div
                key={k.id}
                className={"kb-item" + (currentId === k.id ? " active" : "")}
                onClick={() => setCurrentId(k.id)}
              >
                <div className="name">{k.name}</div>
                {k.description ? <div className="desc">{k.description}</div> : null}
                <div className="meta">
                  <span>{fmtNum(k.documents)} 文档</span>
                  <span>{fmtNum(k.chunks)} 切片</span>
                  {k.embedding_model ? (
                    <span className="badge accent">{k.embedding_model}</span>
                  ) : (
                    <span className="badge">关键词检索</span>
                  )}
                </div>
              </div>
            ))
          ) : (
            <div className="empty">还没有知识库，先创建一个。</div>
          )}
        </div>
      </div>

      <div className="panel">
        {!current ? (
          <div className="empty">选择左侧知识库查看文档与搜索</div>
        ) : (
          <>
            <div className="panel-head">
              <div>
                <h2>{current.kb.name}</h2>
                <div className="panel-sub" style={{ margin: "4px 0 0" }}>
                  {current.kb.description || "无描述"}
                  {current.kb.embedding_model
                    ? " · 向量模型 " + current.kb.embedding_model
                    : " · 关键词检索模式"}
                </div>
              </div>
              <button type="button" className="btn danger sm" onClick={() => void deleteKB()}>
                删除知识库
              </button>
            </div>
            <div className="panel-sub" style={{ marginTop: 8 }}>
              支持粘贴文本或上传纯文本文件（.txt / .md / .csv / .json 等），单文档上限 4 MiB。
            </div>
            {uploadNote ? <div className="note">{uploadNote}</div> : null}
            <div className="inline-form">
              <div className="field small">
                <label>文档标题</label>
                <input
                  value={docTitle}
                  maxLength={200}
                  placeholder="标题"
                  onChange={(e) => setDocTitle(e.target.value)}
                />
              </div>
              <div className="field" style={{ flex: "1 1 100%" }}>
                <label>文档内容</label>
                <textarea
                  rows={4}
                  value={docContent}
                  placeholder="粘贴要入库的文本…"
                  onChange={(e) => setDocContent(e.target.value)}
                />
              </div>
            </div>
            <div className="inline-form">
              <button
                type="button"
                className="btn"
                onClick={() => void addDoc(docTitle.trim() || "未命名文档", docContent)}
              >
                保存文档
              </button>
              <label className="btn ghost" style={{ cursor: "pointer" }}>
                上传文本文件
                <input
                  type="file"
                  accept=".txt,.md,.markdown,.csv,.json,.log,.yaml,.yml,text/plain"
                  style={{ display: "none" }}
                  onChange={(e) => void onFile(e)}
                />
              </label>
            </div>

            <div className="panel-head" style={{ marginTop: 6 }}>
              <h2>文档</h2>
              <span className="muted">{fmtNum(current.docs.length)} 篇</span>
            </div>
            {current.docs.length ? (
              <div className="table-wrap">
                <table>
                  <thead>
                    <tr>
                      <th>标题</th>
                      <th>切片</th>
                      <th>大小</th>
                      <th>状态</th>
                      <th>创建时间</th>
                      <th></th>
                    </tr>
                  </thead>
                  <tbody>
                    {current.docs.map((d) => (
                      <tr key={d.id}>
                        <td>
                          <strong>{d.title}</strong>
                          {d.error ? (
                            <div className="muted" style={{ fontSize: 11 }}>
                              {d.error}
                            </div>
                          ) : null}
                        </td>
                        <td>{fmtNum(d.chunks)}</td>
                        <td>{fmtBytes(d.size)}</td>
                        <td>
                          {d.error ? (
                            <span className="badge warn" title={d.error}>
                              向量化降级
                            </span>
                          ) : (
                            <span className="badge ok">{d.status || "ready"}</span>
                          )}
                        </td>
                        <td className="nowrap">{fmtTime(d.created_at)}</td>
                        <td>
                          <button
                            type="button"
                            className="btn danger sm"
                            onClick={() => void deleteDoc(d)}
                          >
                            删除
                          </button>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            ) : (
              <div className="empty">还没有文档</div>
            )}

            <div className="panel-head" style={{ marginTop: 18 }}>
              <h2>检索测试</h2>
            </div>
            <div className="inline-form">
              <div className="field" style={{ flex: 1 }}>
                <input
                  value={query}
                  onChange={(e) => setQuery(e.target.value)}
                  placeholder="输入问题或关键词，测试检索效果"
                  onKeyDown={(e) => {
                    if (e.key === "Enter") void search();
                  }}
                />
              </div>
              <button type="button" className="btn ghost" disabled={searching} onClick={() => void search()}>
                检索
              </button>
            </div>
            {hits ? (
              hits.length ? (
                hits.map((h, i) => (
                  <div className="hit" key={i}>
                    <div className="hit-head">
                      <strong>#{i + 1}</strong>
                      <span>{h.title}</span>
                      <span className={"badge " + (h.mode === "vector" ? "accent" : "")}>
                        {h.mode === "vector" ? "向量" : "关键词"}
                      </span>
                      <span>分数 {Number(h.score || 0).toFixed(3)}</span>
                      <span>切片 #{h.chunk}</span>
                    </div>
                    <div className="hit-body">{h.content}</div>
                  </div>
                ))
              ) : (
                <div className="empty">没有匹配的片段</div>
              )
            ) : null}
          </>
        )}
      </div>
    </div>
  );
}
