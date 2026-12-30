import { t as tr } from "../i18n";
import { useEffect, useState } from "react";
import type { ChangeEvent } from "react";
import { api, postBlob, uploadForm } from "../api";
import { useApp } from "../context";
import { mediaErr, readFileAsDataURL } from "../utils";

export function MediaPage() {
  const { toast, bots } = useApp();
  const [bot, setBot] = useState("");

  const [imagePrompt, setImagePrompt] = useState("");
  const [imageSize, setImageSize] = useState("1024x1024");
  const [imageUrl, setImageUrl] = useState("");
  const [imageBusy, setImageBusy] = useState(false);

  const [ttsText, setTtsText] = useState("");
  const [ttsVoice, setTtsVoice] = useState("");
  const [ttsUrl, setTtsUrl] = useState("");
  const [ttsBusy, setTtsBusy] = useState(false);

  const [audioFile, setAudioFile] = useState<File | null>(null);
  const [transcript, setTranscript] = useState("");
  const [transcribing, setTranscribing] = useState(false);

  const [docFile, setDocFile] = useState<File | null>(null);
  const [docText, setDocText] = useState("");
  const [parsing, setParsing] = useState(false);

  useEffect(() => {
    return () => {
      if (ttsUrl) URL.revokeObjectURL(ttsUrl);
    };
  }, [ttsUrl]);

  async function generateImage() {
    if (!imagePrompt.trim()) {
      toast(tr("请输入图片描述"), true);
      return;
    }
    setImageBusy(true);
    try {
      const data = await api<{ data_url?: string }>("/api/media/image", {
        method: "POST",
        body: { prompt: imagePrompt.trim(), size: imageSize, ...(bot ? { bot } : {}) },
      });
      setImageUrl(data.data_url || "");
      toast(tr("图片已生成"));
    } catch (e) {
      toast(tr("生成失败：{error}", { error: mediaErr(e) }), true);
    } finally {
      setImageBusy(false);
    }
  }

  async function synthesize() {
    if (!ttsText.trim()) {
      toast(tr("请输入要合成的文字"), true);
      return;
    }
    setTtsBusy(true);
    try {
      const blob = await postBlob("/api/media/speech", {
        text: ttsText.trim(),
        voice: ttsVoice.trim(),
        ...(bot ? { bot } : {}),
      });
      setTtsUrl(URL.createObjectURL(blob));
      toast(tr("语音已合成"));
    } catch (e) {
      toast(tr("合成失败：{error}", { error: mediaErr(e) }), true);
    } finally {
      setTtsBusy(false);
    }
  }

  async function transcribe() {
    if (!audioFile) {
      toast(tr("请选择音频文件"), true);
      return;
    }
    setTranscribing(true);
    try {
      const fd = new FormData();
      if (bot) fd.append("bot", bot);
      fd.append("file", audioFile, audioFile.name);
      const data = await uploadForm<{ text?: string }>("/api/media/transcribe", fd);
      setTranscript(data.text || "");
      toast(tr("转写完成"));
    } catch (e) {
      toast(tr("转写失败：{error}", { error: mediaErr(e) }), true);
    } finally {
      setTranscribing(false);
    }
  }

  async function parseDoc() {
    if (!docFile) {
      toast(tr("请选择文档文件"), true);
      return;
    }
    if (docFile.size > 12 * 1024 * 1024) {
      toast(tr("文件过大（上限约 12 MB）"), true);
      return;
    }
    setParsing(true);
    try {
      const dataUrl = await readFileAsDataURL(docFile);
      const idx = dataUrl.indexOf(",");
      const base64 = idx >= 0 ? dataUrl.slice(idx + 1) : dataUrl;
      const data = await api<{ text?: string }>("/api/media/parse", {
        method: "POST",
        body: { filename: docFile.name, content_base64: base64, ...(bot ? { bot } : {}) },
      });
      setDocText(data.text || "");
      toast(tr("文档解析完成"));
    } catch (e) {
      toast(tr("解析失败：{error}", { error: mediaErr(e) }), true);
    } finally {
      setParsing(false);
    }
  }

  function onAudioPick(e: ChangeEvent<HTMLInputElement>) {
    const f = e.target.files && e.target.files[0];
    setAudioFile(f || null);
  }
  function onDocPick(e: ChangeEvent<HTMLInputElement>) {
    const f = e.target.files && e.target.files[0];
    setDocFile(f || null);
  }

  return (
    <>
      <div className="panel" style={{ marginBottom: 16 }}>
        <div className="inline-form" style={{ margin: 0, alignItems: "flex-end" }}>
          <div className="field small">
            <label>{tr("目标机器人（影响使用的媒体模型与工作区）")}</label>
            <select value={bot} onChange={(e) => setBot(e.target.value)}>
              <option value="">{tr("默认机器人")}</option>
              {bots.map((b) => (
                <option key={b.name} value={b.name}>
                  {b.name}
                  {b.default ? tr("（默认）") : ""}
                </option>
              ))}
            </select>
          </div>
        </div>
      </div>
      <div className="panel">
        <div className="panel-head">
          <h2>{tr("图片生成")}</h2>
        </div>
        <div className="inline-form">
          <div className="field" style={{ flex: 1 }}>
            <label>{tr("图片描述")}</label>
            <input
              value={imagePrompt}
              placeholder={tr("描述你想要的画面，越具体越好")}
              onChange={(e) => setImagePrompt(e.target.value)}
            />
          </div>
          <div className="field small">
            <label>{tr("尺寸")}</label>
            <select value={imageSize} onChange={(e) => setImageSize(e.target.value)}>
              <option value="1024x1024">1024x1024</option>
              <option value="1792x1024">1792x1024</option>
              <option value="1024x1792">1024x1792</option>
              <option value="512x512">512x512</option>
            </select>
          </div>
          <button type="button" className="btn" disabled={imageBusy} onClick={() => void generateImage()}>
            {imageBusy ? tr("生成中…") : tr("生成图片")}
          </button>
        </div>
        {imageUrl ? (
          <div className="media-result">
            <img src={imageUrl} alt={tr("生成的图片")} />
            <a className="btn ghost sm" href={imageUrl} download="generated.png">
              {tr("下载图片")}</a>
          </div>
        ) : null}
      </div>

      <div className="two-col" style={{ marginTop: 16 }}>
        <div className="panel">
          <div className="panel-head">
            <h2>{tr("语音合成（TTS）")}</h2>
          </div>
          <div className="field">
            <label>{tr("文字内容")}</label>
            <textarea
              rows={4}
              value={ttsText}
              placeholder={tr("输入要朗读的文字…")}
              onChange={(e) => setTtsText(e.target.value)}
            />
          </div>
          <div className="field">
            <label>{tr("音色（可选，留空使用默认）")}</label>
            <input
              value={ttsVoice}
              placeholder="alloy / nova / onyx…"
              onChange={(e) => setTtsVoice(e.target.value)}
            />
          </div>
          <button type="button" className="btn" disabled={ttsBusy} onClick={() => void synthesize()}>
            {ttsBusy ? tr("合成中…") : tr("合成语音")}
          </button>
          {ttsUrl ? (
            <div className="media-result">
              <audio controls src={ttsUrl} />
              <a className="btn ghost sm" href={ttsUrl} download="speech.mp3">
                {tr("下载音频")}</a>
            </div>
          ) : null}
        </div>

        <div className="panel">
          <div className="panel-head">
            <h2>{tr("语音转写（STT）")}</h2>
          </div>
          <p className="panel-sub">
            {tr("选择音频文件（mp3 / wav / ogg / m4a / webm 等，上限 16 MiB），由服务端 stt_model 转写为文字。")}</p>
          <div className="file-row">
            <input type="file" accept="audio/*" onChange={onAudioPick} />
          </div>
          <button
            type="button"
            className="btn"
            disabled={transcribing || !audioFile}
            onClick={() => void transcribe()}
          >
            {transcribing ? tr("转写中…") : tr("开始转写")}
          </button>
          {transcript ? (
            <div className="media-result">
              <div className="media-text">{transcript}</div>
            </div>
          ) : null}
        </div>
      </div>

      <div className="panel" style={{ marginTop: 16 }}>
        <div className="panel-head">
          <h2>{tr("文档解析")}</h2>
        </div>
        <p className="panel-sub">
          {tr("支持 txt / md / csv / html / json / docx / xlsx / pptx / pdf，提取纯文本供查看或复制。")}</p>
        <div className="file-row">
          <input
            type="file"
            accept=".txt,.md,.markdown,.csv,.json,.html,.htm,.docx,.xlsx,.pptx,.pdf,text/plain"
            onChange={onDocPick}
          />
          <button type="button" className="btn" disabled={parsing || !docFile} onClick={() => void parseDoc()}>
            {parsing ? tr("解析中…") : tr("解析文档")}
          </button>
        </div>
        {docText ? (
          <div className="media-result">
            <div className="media-text">{docText}</div>
          </div>
        ) : null}
      </div>
    </>
  );
}
