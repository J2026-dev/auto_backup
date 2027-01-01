import { afterEach, describe, expect, it, vi } from "vitest";
import { checkAuth, initAdmin, login, logout } from "./auth";
import { apiDelete, apiGet, apiPost, apiPut, endSession, setSessionExpiredHandler } from "./http";
import { changePassword, confirmImport, exportSystemData, importSystemData } from "./system";
import { downloadDiagnosticBundle } from "./diagnostic";

const credentials = { username: "admin", password: "legacy" };
const ok = (data: unknown) => Response.json({ ok: true, data });
const session = (csrf_token: string) => ok({ initialized: true, authenticated: true, username: "admin", csrf_token });
const unauthorized = () => Response.json({ error: "unauthorized" }, { status: 401 });

afterEach(() => {
  setSessionExpiredHandler(undefined);
  endSession();
  vi.unstubAllGlobals();
});

describe("authenticated requests", () => {
  it("shares one token lookup and covers JSON, bodyless and multipart writes", async () => {
    const fetchMock = vi.fn(async (path: string, _init: RequestInit) =>
      path === "/api/auth/check" ? session("shared") : ok({ valid: true }));
    vi.stubGlobal("fetch", fetchMock);
    await Promise.all([
      apiPost("/post", { a: 1 }), apiPut("/put", {}), apiDelete("/delete"),
      importSystemData(new File(["zip"], "test.zip")), confirmImport(),
    ]);
    const calls = fetchMock.mock.calls;
    expect(calls.filter(([path]) => path === "/api/auth/check")).toHaveLength(1);
    expect(calls).toHaveLength(6);
    for (const [path, init] of calls) {
      const headers = new Headers(init.headers);
      expect(headers.get("X-CSRF-Token")).toBe(path === "/api/auth/check" ? null : "shared");
      if (path === "/api/system/import") {
        expect(init.body).toBeInstanceOf(FormData);
        expect(headers.has("Content-Type")).toBe(false);
      }
    }
  });

  it("never sends a write if the authenticated check lacks a CSRF token", async () => {
    const fetchMock = vi.fn().mockResolvedValue(session(""));
    vi.stubGlobal("fetch", fetchMock);
    await expect(apiPost("/write")).rejects.toMatchObject({ status: 403 });
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("skips CSRF for login and init, uses their new tokens and exempts bad credentials from redirects", async () => {
    const expired = vi.fn();
    setSessionExpiredHandler(expired);
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(ok({ username: "admin", csrf_token: "init-token" }))
      .mockResolvedValueOnce(ok({}))
      .mockResolvedValueOnce(unauthorized())
      .mockResolvedValueOnce(ok({ username: "admin", csrf_token: "login-token" }))
      .mockResolvedValueOnce(ok({}));
    vi.stubGlobal("fetch", fetchMock);
    await initAdmin({ ...credentials, password: "a".repeat(12), bootstrap_token: "setup" });
    await apiPost("/first");
    await expect(login(credentials)).rejects.toMatchObject({ status: 401 });
    expect(expired).not.toHaveBeenCalled();
    await login(credentials);
    await logout();
    expect(fetchMock.mock.calls.map(([, init]) => init.headers.get("X-CSRF-Token")))
      .toEqual([null, "init-token", null, null, "login-token"]);
    expect(expired).toHaveBeenCalledOnce();
  });

  it("ends the session once on simultaneous 401s, including downloads, and ignores a late old response", async () => {
    let finish!: (response: Response) => void;
    const slow = new Promise<Response>((resolve) => { finish = resolve; });
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(session("old"))
      .mockReturnValueOnce(slow)
      .mockResolvedValueOnce(unauthorized())
      .mockResolvedValueOnce(unauthorized())
      .mockResolvedValueOnce(session("new"))
      .mockResolvedValueOnce(ok({}));
    vi.stubGlobal("fetch", fetchMock);
    const expired = vi.fn();
    setSessionExpiredHandler(expired);
    await checkAuth();
    const old = apiGet("/slow");
    await Promise.all([
      expect(exportSystemData()).rejects.toMatchObject({ status: 401 }),
      expect(downloadDiagnosticBundle([])).rejects.toMatchObject({ status: 401 }),
    ]);
    await login(credentials);
    finish(unauthorized());
    await expect(old).rejects.toMatchObject({ status: 401 });
    await apiPost("/write");
    expect(fetchMock.mock.calls.at(-1)?.[1].headers.get("X-CSRF-Token")).toBe("new");
    expect(expired).toHaveBeenCalledOnce();
  });

  it("does not let a previous session's delayed check overwrite the login token or send a queued write", async () => {
    let finish!: (response: Response) => void;
    const slow = new Promise<Response>((resolve) => { finish = resolve; });
    const fetchMock = vi.fn().mockReturnValueOnce(slow).mockResolvedValueOnce(session("new")).mockResolvedValueOnce(ok({}));
    vi.stubGlobal("fetch", fetchMock);
    const old = apiPost("/old");
    await login(credentials);
    finish(session("stale"));
    await expect(old).rejects.toMatchObject({ status: 401 });
    await apiPost("/new");
    expect(fetchMock.mock.calls.map(([path]) => path)).toEqual(["/api/auth/check", "/api/auth/login", "/new"]);
    expect(fetchMock.mock.calls[2][1].headers.get("X-CSRF-Token")).toBe("new");
  });

  it("keeps a session on a wrong password (403) and ends it on successful change", async () => {
    const expired = vi.fn();
    setSessionExpiredHandler(expired);
    const fetchMock = vi.fn().mockResolvedValueOnce(session("csrf"))
      .mockResolvedValueOnce(Response.json({ error: "wrong password" }, { status: 403 }))
      .mockResolvedValueOnce(ok({}));
    vi.stubGlobal("fetch", fetchMock);
    const body = { current_password: "legacy", new_password: "a".repeat(12) };
    await expect(changePassword(body)).rejects.toMatchObject({ status: 403 });
    expect(expired).not.toHaveBeenCalled();
    await changePassword(body);
    expect(expired).toHaveBeenCalledOnce();
    expect(fetchMock.mock.calls[2][1].headers.get("X-CSRF-Token")).toBe("csrf");
  });
});
