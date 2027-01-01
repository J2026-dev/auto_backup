import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import { AuthGate } from "./auth-gate";
import { LoginPage } from "./login-page";
import { SetupPage } from "./setup-page";

function renderAuth(page: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/login"]}>{page}</MemoryRouter>
    </QueryClientProvider>,
  );
  return userEvent.setup();
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("管理员入口", () => {
  it("支持显示和隐藏密码，不修改提交值，登录失败可重试", async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(Response.json({ error: "invalid credentials" }, { status: 401 }))
      .mockResolvedValueOnce(Response.json({ username: "admin" }));
    vi.stubGlobal("fetch", fetchMock);
    const complete = vi.fn();
    const user = renderAuth(<LoginPage onComplete={complete} />);
    expect(screen.getByText("auto_backup")).toBeInTheDocument();
    const password = screen.getByLabelText("密码");
    expect(password).toHaveAttribute("autocomplete", "current-password");
    await user.type(password, " pass word ");
    await user.click(screen.getByRole("button", { name: "显示密码" }));
    expect(password).toHaveAttribute("type", "text");
    await user.click(screen.getByRole("button", { name: "隐藏密码" }));
    expect(password).toHaveAttribute("type", "password");
    await user.click(screen.getByRole("button", { name: "登录" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("用户名或密码不正确");
    expect(complete).not.toHaveBeenCalled();
    expect(JSON.parse(fetchMock.mock.calls[0][1].body)).toEqual({ username: "admin", password: " pass word " });
    await user.click(screen.getByRole("button", { name: "登录" }));
    await waitFor(() => expect(complete).toHaveBeenCalledOnce());
  });

  it("初始化要求令牌，按 UTF-8 字节校验新密码，且不提交确认密码", async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(Response.json({ username: "admin" }));
    vi.stubGlobal("fetch", fetchMock);
    const complete = vi.fn();
    const user = renderAuth(<SetupPage onComplete={complete} />);
    const submit = screen.getByRole("button", { name: "完成设置" });
    const token = screen.getByLabelText("初始化令牌");
    expect(token).toBeRequired();
    expect(screen.getByText("docker exec auto_backup cat /data/bootstrap.token")).toBeInTheDocument();
    await user.type(screen.getByLabelText("密码"), "测试密");
    await user.type(screen.getByLabelText("确认密码"), "测试密");
    await user.click(submit);
    expect(fetchMock).not.toHaveBeenCalled();
    await user.type(token, "bootstrap-key");
    await user.click(submit);
    expect(screen.getByRole("alert")).toHaveTextContent("12 到 72 字节");
    await user.type(screen.getByLabelText("密码"), "码");
    await user.click(submit);
    expect(screen.getByRole("alert")).toHaveTextContent("两次输入的密码不一致");
    expect(fetchMock).not.toHaveBeenCalled();
    await user.type(screen.getByLabelText("确认密码"), "码");
    await user.click(submit);
    await waitFor(() => expect(complete).toHaveBeenCalledOnce());
    expect(fetchMock.mock.calls[0][0]).toBe("/api/auth/init");
    expect(JSON.parse(fetchMock.mock.calls[0][1].body)).toEqual({ username: "admin", password: "测试密码", bootstrap_token: "bootstrap-key" });
  });

  it("检查失败不误入初始化，重试后已登录用户从登录路由返回概览", async () => {
    vi.stubGlobal("fetch", vi.fn()
      .mockRejectedValueOnce(new Error("offline"))
      .mockResolvedValueOnce(Response.json({ initialized: true, authenticated: true, username: "admin" })));
    const user = renderAuth(
      <Routes>
        <Route path="/login" element={<AuthGate />} />
        <Route path="/" element={<h1>概览</h1>} />
      </Routes>,
    );
    const retry = await screen.findByRole("button", { name: "重试" });
    expect(screen.queryByText("初始化管理员")).not.toBeInTheDocument();
    await user.click(retry);
    expect(await screen.findByRole("heading", { name: "概览" })).toBeInTheDocument();
  });
});
