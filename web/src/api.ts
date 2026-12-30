import { t as tr } from "./i18n";
export class ApiError extends Error {
  status: number;

  constructor(message: string, status: number) {
    super(message);
    this.name = "ApiError";
    this.status = status;
  }
}

async function parseBody(res: Response): Promise<any> {
  const text = await res.text();
  if (!text) return null;
  try {
    return JSON.parse(text);
  } catch {
    return { raw: text };
  }
}

function defaultMessage(status: number): string {
  switch (status) {
    case 400:
      return tr("请求参数有误，请检查后重试");
    case 401:
      return tr("登录已过期，请重新登录");
    case 403:
      return tr("没有权限执行此操作");
    case 404:
      return tr("请求的资源不存在");
    case 409:
      return tr("操作冲突，请刷新后重试");
    case 413:
      return tr("提交的内容过大");
    case 429:
      return tr("请求过于频繁，请稍后再试");
    default:
      return status >= 500 ? tr("服务暂时不可用，请稍后重试") : tr("请求失败（HTTP {status}）", { status: status });
  }
}

function messageFor(res: Response, data: any): string {
  if (data && data.error) {
    if (typeof data.error === "string") return data.error;
    if (data.error.message) return data.error.message;
  }
  return defaultMessage(res.status);
}

function notifyUnauthorized(path: string) {
  if (path.startsWith("/api/auth/")) return;
  try {
    window.dispatchEvent(new Event("mb:unauthorized"));
  } catch {
    /* ignore */
  }
}

async function send(path: string, init: RequestInit): Promise<Response> {
  let res: Response;
  try {
    res = await fetch(path, init);
  } catch (e) {
    // Preserve aborts (callers such as chat streaming handle them explicitly).
    if (e instanceof DOMException && e.name === "AbortError") throw e;
    throw new ApiError(tr("无法连接服务器，请检查网络或确认服务正在运行"), 0);
  }
  if (res.status === 401) notifyUnauthorized(path);
  return res;
}

export async function api<T = any>(
  path: string,
  opts: { method?: string; body?: unknown; signal?: AbortSignal } = {},
): Promise<T> {
  const init: RequestInit = {
    method: opts.method || "GET",
    credentials: "same-origin",
    headers: {},
  };
  if (opts.signal) init.signal = opts.signal;
  if (opts.body !== undefined) {
    init.headers = { "Content-Type": "application/json" };
    init.body = JSON.stringify(opts.body);
  }
  const res = await send(path, init);
  const data = await parseBody(res);
  if (!res.ok) throw new ApiError(messageFor(res, data), res.status);
  return data as T;
}

export async function uploadForm<T = any>(path: string, form: FormData): Promise<T> {
  const res = await send(path, { method: "POST", credentials: "same-origin", body: form });
  const data = await parseBody(res);
  if (!res.ok) throw new ApiError(messageFor(res, data), res.status);
  return data as T;
}

export async function postBlob(path: string, body: unknown): Promise<Blob> {
  const res = await send(path, {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  if (!res.ok) {
    const data = await parseBody(res);
    throw new ApiError(messageFor(res, data), res.status);
  }
  return res.blob();
}

export function errMsg(e: unknown): string {
  if (e instanceof Error) return e.message;
  return String(e);
}
