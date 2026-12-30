import { getLang, t as tr } from "./i18n";

function locale(): string {
  return getLang() === "zh" ? "zh-CN" : "en-US";
}

export function fmtNum(n: unknown): string {
  return Number(n || 0).toLocaleString(locale());
}

export function fmtUSD(usd: unknown): string {
  const v = Number(usd || 0);
  if (v === 0) return "$0.00";
  if (v < 0.01) return "$" + v.toFixed(6).replace(/0+$/, "").replace(/\.$/, "");
  return "$" + v.toFixed(2);
}

export function fmtMicrosToUSD(micros: unknown): string {
  return fmtUSD(Number(micros || 0) / 1e6);
}

export function fmtTime(iso?: string | null): string {
  if (!iso) return "—";
  const d = new Date(iso);
  if (isNaN(d.getTime())) return "—";
  return d.toLocaleString(locale(), { hour12: false });
}

/** Join display names using the locale-appropriate list separator. */
export function joinNames(list: string[]): string {
  return list.join(getLang() === "zh" ? "、" : ", ");
}

export function fmtBytes(n: unknown): string {
  const v = Number(n || 0);
  if (v < 1024) return v + " B";
  if (v < 1024 * 1024) return (v / 1024).toFixed(1) + " KB";
  return (v / 1024 / 1024).toFixed(2) + " MB";
}

export function fmtRelative(iso?: string | null): string {
  if (!iso) return "";
  const t = new Date(iso).getTime();
  if (isNaN(t)) return "";
  const diff = Date.now() - t;
  if (diff < 0) return tr("刚刚");
  if (diff < 60_000) return tr("刚刚");
  if (diff < 3_600_000) return tr("{n} 分钟前", { n: Math.floor(diff / 60_000) });
  if (diff < 86_400_000) return tr("{n} 小时前", { n: Math.floor(diff / 3_600_000) });
  if (diff < 7 * 86_400_000) return tr("{n} 天前", { n: Math.floor(diff / 86_400_000) });
  return new Date(t).toLocaleDateString(locale());
}

/** Copy text to clipboard with a legacy fallback for non-secure contexts. */
export async function copyText(text: string): Promise<boolean> {
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch {
    /* fall through to execCommand */
  }
  try {
    const ta = document.createElement("textarea");
    ta.value = text;
    ta.setAttribute("readonly", "");
    ta.style.position = "fixed";
    ta.style.top = "-1000px";
    ta.style.opacity = "0";
    document.body.appendChild(ta);
    ta.select();
    const ok = document.execCommand("copy");
    document.body.removeChild(ta);
    return ok;
  } catch {
    return false;
  }
}

export function mediaErr(e: unknown): string {
  if (e instanceof Error && "status" in e && (e as { status?: number }).status === 501) {
    return tr("服务端未启用媒体功能（请在配置中设置 stt_model / tts_model / image_model）");
  }
  return e instanceof Error ? e.message : tr("请求失败");
}

export function readFileAsDataURL(file: File): Promise<string> {
  return new Promise((resolve, reject) => {
    const fr = new FileReader();
    fr.onload = () => resolve(String(fr.result || ""));
    fr.onerror = () => reject(new Error(tr("读取文件失败")));
    fr.readAsDataURL(file);
  });
}

/** Shrink an image to a JPEG data URL so vision requests stay small. */
export function imageFileToDataURL(file: File, maxDim = 1280, quality = 0.82): Promise<string> {
  return readFileAsDataURL(file).then(
    (raw) =>
      new Promise<string>((resolve, reject) => {
        const img = new Image();
        img.onload = () => {
          try {
            const w = img.naturalWidth || img.width;
            const h = img.naturalHeight || img.height;
            const scale = Math.min(1, maxDim / Math.max(w, h));
            const cw = Math.max(1, Math.round(w * scale));
            const ch = Math.max(1, Math.round(h * scale));
            const canvas = document.createElement("canvas");
            canvas.width = cw;
            canvas.height = ch;
            const ctx = canvas.getContext("2d");
            if (!ctx) {
              reject(new Error(tr("无法处理图片")));
              return;
            }
            ctx.fillStyle = "#fff";
            ctx.fillRect(0, 0, cw, ch);
            ctx.drawImage(img, 0, 0, cw, ch);
            resolve(canvas.toDataURL("image/jpeg", quality));
          } catch (err) {
            reject(err);
          }
        };
        img.onerror = () => reject(new Error(tr("不是有效的图片文件")));
        img.src = raw;
      }),
  );
}
