import type { AuthCheck } from "@/types/api";

export class ApiError extends Error {
  status: number;
  body: unknown;

  constructor(message: string, status: number, body: unknown) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.body = body;
  }
}

let generation = 0;
let csrfToken = "";
let checking: Promise<AuthCheck> | undefined;
let expired = false;
let onExpired: (() => void) | undefined;

export function setSessionExpiredHandler(handler?: () => void) {
  onExpired = handler;
}

// Invalidate in-flight checks and responses before switching sessions.
function resetSession(token = "") {
  generation++;
  checking = undefined;
  csrfToken = token;
  expired = false;
}

export function endSession() {
  if (expired) return;
  resetSession();
  expired = true;
  onExpired?.();
}

function assertCurrent(start: number) {
  if (start !== generation) throw new ApiError("登录状态已变更", 401, null);
}

export function readSession(): Promise<AuthCheck> {
  if (checking) return checking;
  const start = generation;
  checking = apiGet<AuthCheck>("/api/auth/check").then((data) => {
    assertCurrent(start);
    csrfToken = data.authenticated ? data.csrf_token ?? "" : "";
    if (data.authenticated) expired = false;
    return data;
  }).finally(() => {
    if (generation === start) checking = undefined;
  });
  return checking;
}

function isEntry(path: string) {
  return path === "/api/auth/login" || path === "/api/auth/init";
}

export async function apiFetch(path: string, init: RequestInit = {}): Promise<Response> {
  const start = generation;
  const headers = new Headers(init.headers);
  if (init.body && !(init.body instanceof FormData) && !headers.has("Content-Type")) {
    headers.set("Content-Type", "application/json");
  }
  const write = (init.method ?? "GET").toUpperCase() !== "GET";
  if (write && !isEntry(path)) {
    if (!csrfToken) {
      const session = await readSession();
      assertCurrent(start);
      if (!session.authenticated) {
        endSession();
        throw new ApiError("请重新登录", 401, null);
      }
      if (!csrfToken) throw new ApiError("无法获取 CSRF 令牌，请刷新页面重试", 403, null);
    }
    headers.set("X-CSRF-Token", csrfToken);
  }
  const response = await fetch(path, { ...init, headers, credentials: "same-origin", mode: "same-origin" });
  if (!isEntry(path)) {
    assertCurrent(start);
    if (response.status === 401) {
      endSession();
      throw new ApiError("请重新登录", 401, null);
    }
  }
  return response;
}

export async function requestWithStatus<T>(path: string, init: RequestInit = {}) {
  const start = generation;
  const response = await apiFetch(path, init);
  const body = await parseBody(response);
  if (!isEntry(path)) assertCurrent(start);

  if (!response.ok) {
    throw new ApiError(errorMessage(body, response.statusText), response.status, body);
  }
  if (isObject(body) && body.ok === false) {
    throw new ApiError(errorMessage(body, "request failed"), response.status, body);
  }
  if (isObject(body) && "error" in body && typeof body.error === "string") {
    throw new ApiError(errorMessage(body, "request failed"), response.status, body);
  }
  const data = isObject(body) && body.ok === true && "data" in body ? body.data : body;
  if (isEntry(path)) {
    resetSession(isObject(data) && typeof data.csrf_token === "string" ? data.csrf_token : "");
  }
  return { status: response.status, data: data as T };
}

export async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  return (await requestWithStatus<T>(path, init)).data;
}

export const apiGet = <T>(path: string) => request<T>(path);
export const apiPost = <T>(path: string, body?: unknown) =>
  request<T>(path, { method: "POST", body: body === undefined ? undefined : JSON.stringify(body) });
export const apiPut = <T>(path: string, body?: unknown) =>
  request<T>(path, { method: "PUT", body: body === undefined ? undefined : JSON.stringify(body) });
export const apiDelete = (path: string) => request<void>(path, { method: "DELETE" });

async function parseBody(response: Response): Promise<unknown> {
  const text = await response.text();
  if (!text) return undefined;
  try {
    return JSON.parse(text);
  } catch {
    return text;
  }
}

function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null;
}

function errorMessage(body: unknown, fallback: string): string {
  if (isObject(body) && typeof body.error === "string") {
    if (typeof body.detail === "string" && body.detail.trim()) {
      return `${body.error}: ${body.detail}`;
    }
    return body.error;
  }
  if (typeof body === "string" && body.trim()) return body;
  return fallback;
}
