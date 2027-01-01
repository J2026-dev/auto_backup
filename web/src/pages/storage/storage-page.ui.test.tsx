import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, expect, it, vi } from "vitest";
import { StoragePage } from "./storage-page";

beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= vi.fn();
  Element.prototype.releasePointerCapture ??= vi.fn();
  Element.prototype.scrollIntoView ??= vi.fn();
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const saved = {
  id: "dav", name: "Cloud", rclone_type: "webdav", created_at: "2026-05-25T00:00:00Z",
  rclone_config: { url: "https://server.test/dav/", user: "name", pass: "[redacted]", depth: "1" },
};

function setup() {
  const user = userEvent.setup();
  const requests: { path: string; body: unknown }[] = [];
  const storage = [{ ...saved, id: "bucket", name: "Bucket", rclone_type: "s3", rclone_config: {} }, saved];
  vi.stubGlobal("fetch", vi.fn(async (path: string, init: RequestInit) => {
    if (path === "/api/auth/check") return Response.json({ authenticated: true, csrf_token: "test-csrf" });
    if (init.method === "POST" || init.method === "PUT") {
      const body = init.body ? JSON.parse(String(init.body)) : undefined;
      requests.push({ path, body });
      const data = !path.endsWith("/test") ? saved : body?.verify_write
        ? { ok: false, error: "删除失败", latency_ms: 12 }
        : { ok: true, latency_ms: 8 };
      return Response.json({ ok: true, data });
    }
    return Response.json({ ok: true, data: path.endsWith("/providers") ? [] : storage });
  }));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={client}><StoragePage /></QueryClientProvider>);
  async function menu(action: RegExp) {
    await user.click(await screen.findByRole("button", { name: "Cloud 操作" }));
    await user.click(await screen.findByRole("menuitem", { name: action }));
  }
  async function click(name: string) {
    await user.click(await screen.findByRole("button", { name }));
  }
  return { user, requests, menu, click };
}

function change(label: string, value: string) {
  fireEvent.change(screen.getByLabelText(label), { target: { value } });
}

it("starts on WebDAV, validates before both actions and only verifies writes after confirmation", async () => {
  const { user, requests, click } = setup();
  await click("添加存储");
  expect(screen.getByLabelText("存储类型")).toHaveTextContent("WebDAV");
  expect(screen.getByLabelText("服务商（vendor）")).toHaveTextContent("other");
  change("名称", "New");
  change("WebDAV URL", "https://cloud.test/dav/?");
  await click("测试连接");
  expect(screen.getByRole("alert")).toHaveTextContent("查询参数");
  await click("保存配置");
  expect(requests).toEqual([]);
  change("WebDAV URL", "https://cloud.test/dav/");
  change("账号（用户名）", " user ");
  change("应用密码或密码", " app password ");
  await user.click(screen.getByLabelText("服务商（vendor）"));
  await user.click(await screen.findByRole("option", { name: /Nextcloud/ }));
  await click("测试连接");
  expect(await screen.findByRole("status")).toHaveTextContent("列目录测试通过（8 ms）");
  const draft = { rclone_type: "webdav", rclone_config: { vendor: "nextcloud", url: "https://cloud.test/dav/", user: "user", pass: " app password " } };
  expect(requests).toEqual([{ path: "/api/storage/test", body: draft }]);
  await click("写入校验");
  expect(screen.getByText(/下载校验内容后删除/)).toBeVisible();
  await click("取消");
  expect(requests).toHaveLength(1);
  await click("写入校验");
  await click("确认写入并校验");
  await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("失败：删除失败（12 ms）"));
  expect(requests[1]).toEqual({ path: "/api/storage/test", body: { ...draft, verify_write: true } });
  await click("保存配置");
  await waitFor(() => expect(requests[2]).toEqual({ path: "/api/storage", body: { ...draft, name: "New" } }));
});

it("sends the edited draft to the saved test route, retains masked secrets, and requires a new password on origin change", async () => {
  const { requests, menu, click, user } = setup();
  await menu(/编辑/);
  const password = screen.getByLabelText("应用密码或密码");
  expect(password).toHaveValue("");
  expect(password).toHaveAttribute("type", "password");
  change("应用密码或密码", "temp");
  change("应用密码或密码", "");
  change("WebDAV URL", "https://server.test/other/");
  await click("写入校验");
  await click("确认写入并校验");
  expect(await screen.findByRole("status")).toHaveTextContent("删除失败");
  expect(requests).toEqual([{ path: "/api/storage/dav/test", body: {
    rclone_type: "webdav", verify_write: true,
    rclone_config: { ...saved.rclone_config, vendor: "other", url: "https://server.test/other/" },
  } }]);
  change("WebDAV URL", "https://other.test/dav/");
  expect(screen.queryByRole("status")).toBeNull();
  await click("测试连接");
  await click("保存配置");
  expect(screen.getByRole("alert")).toHaveTextContent("重新输入密钥");
  expect(requests).toHaveLength(1);
  await user.click(screen.getByRole("tab", { name: "高级模式" }));
  expect(screen.getByLabelText("参数值 pass")).toHaveAttribute("type", "password");
  change("参数值 pass", "new password");
  await click("保存配置");
  await waitFor(() => expect(requests[1]).toEqual({ path: "/api/storage/dav", body: {
    name: "Cloud", rclone_type: "webdav", rclone_config: {
      ...saved.rclone_config, vendor: "other", pass: "new password", url: "https://other.test/dav/",
    },
  } }));
  await click("添加存储");
  expect(screen.getByLabelText("名称")).toHaveValue("");
  expect(screen.getByLabelText("WebDAV URL")).toHaveValue("");
});

it("keeps type drafts separate and does not submit advanced editor buttons", async () => {
  const { requests, menu, click, user } = setup();
  await menu(/编辑/);
  await user.click(screen.getByLabelText("存储类型"));
  await user.click(await screen.findByRole("option", { name: "SFTP" }));
  expect(screen.queryByRole("button", { name: "写入校验" })).toBeNull();
  expect(screen.getByLabelText("密码")).toHaveValue("");
  change("主机地址", "sftp.test");
  await user.click(screen.getByRole("tab", { name: "高级模式" }));
  await click("添加配置项");
  await user.type(screen.getByLabelText("参数名 2"), "port");
  change("参数值 port", "2345");
  expect(requests).toEqual([]);
  await click("测试连接");
  expect(await screen.findByRole("status")).toHaveTextContent("通过");
  expect(requests[0]).toEqual({ path: "/api/storage/dav/test", body: { rclone_type: "sftp", rclone_config: { host: "sftp.test", port: "2345" } } });
  await user.click(screen.getByLabelText("存储类型"));
  await user.click(await screen.findByRole("option", { name: "WebDAV" }));
  expect(screen.getByLabelText("WebDAV URL")).toHaveValue(saved.rclone_config.url);
  expect(screen.queryByRole("status")).toBeNull();
  await click("保存配置");
  await waitFor(() => expect(requests[1]).toEqual({ path: "/api/storage/dav", body: {
    name: "Cloud", rclone_type: "webdav", rclone_config: { ...saved.rclone_config, vendor: "other" },
  } }));
});

it("prioritizes WebDAV in the list, with a bodyless default test and a separate confirmed write", async () => {
  const { requests, menu, click } = setup();
  expect((await screen.findAllByRole("button", { name: /操作/ }))[0]).toHaveAccessibleName("Cloud 操作");
  await menu(/测试连接/);
  expect(await screen.findByRole("status")).toHaveTextContent("Cloud · 列目录测试通过");
  expect(requests).toEqual([{ path: "/api/storage/dav/test", body: undefined }]);
  await menu(/写入校验/);
  expect(requests).toHaveLength(1);
  await click("确认写入并校验");
  await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("删除失败"));
  expect(requests[1]).toEqual({ path: "/api/storage/dav/test", body: { verify_write: true } });
});
