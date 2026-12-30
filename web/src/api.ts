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

function messageFor(res: Response, data: any): string {
  let msg = "HTTP " + res.status;
  if (data && data.error) {
    msg = typeof data.error === "string" ? data.error : data.error.message || msg;
  }
  return msg;
}

export async function api<T = any>(
  path: string,
  opts: { method?: string; body?: unknown } = {},
): Promise<T> {
  const init: RequestInit = {
    method: opts.method || "GET",
    credentials: "same-origin",
    headers: {},
  };
  if (opts.body !== undefined) {
    init.headers = { "Content-Type": "application/json" };
    init.body = JSON.stringify(opts.body);
  }
  const res = await fetch(path, init);
  const data = await parseBody(res);
  if (!res.ok) throw new ApiError(messageFor(res, data), res.status);
  return data as T;
}

export async function uploadForm<T = any>(path: string, form: FormData): Promise<T> {
  const res = await fetch(path, { method: "POST", credentials: "same-origin", body: form });
  const data = await parseBody(res);
  if (!res.ok) throw new ApiError(messageFor(res, data), res.status);
  return data as T;
}

export async function postBlob(path: string, body: unknown): Promise<Blob> {
  const res = await fetch(path, {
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
  return e instanceof Error ? e.message : String(e);
}
