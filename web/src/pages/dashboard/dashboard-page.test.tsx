import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import { DashboardPage } from "./dashboard-page";

function renderDashboard(responses: Record<string, unknown> = {}) {
  const data: Record<string, unknown> = {
    "/ready": { ok: true, status: "ready" },
    "/api/agents": [],
    "/api/policies": [],
    "/api/tasks?limit=200": [],
    ...responses,
  };
  const fetchMock = vi.fn(async (path: string) => {
    const body = data[path];
    if (body instanceof Error) throw body;
    return Response.json(body);
  });
  vi.stubGlobal("fetch", fetchMock);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter><DashboardPage /></MemoryRouter>
    </QueryClientProvider>,
  );
  return fetchMock;
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("DashboardPage", () => {
  it("区分加载与空数据，保留配置入口并支持刷新", async () => {
    const user = userEvent.setup();
    const fetchMock = renderDashboard();
    expect(screen.queryByText("暂无任务记录")).not.toBeInTheDocument();
    expect(await screen.findByText("暂无任务记录")).toBeInTheDocument();
    expect(await screen.findByText("暂无节点")).toBeInTheDocument();
    expect(await screen.findByText("暂无策略")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /添加节点/ })).toHaveAttribute("href", "/nodes");
    expect(screen.getByRole("link", { name: /添加存储/ })).toHaveAttribute("href", "/storage");
    expect(screen.getByRole("link", { name: /创建策略/ })).toHaveAttribute("href", "/policies");
    const refresh = screen.getByRole("button", { name: "刷新概览" });
    await waitFor(() => expect(refresh).toBeEnabled());
    fetchMock.mockClear();
    await user.click(refresh);
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(4));
  });

  it("使用真实节点名，按时间窗口分类任务，并保留节点筛选链接", async () => {
    const hour = 3_600_000;
    const task = (id: number, status: string, hours: number) => ({
      id: String(id), agent_id: "node/a+b", status, type: "backup",
      created_at: new Date(Date.now() - hours * hour).toISOString(),
    });
    renderDashboard({
      "/api/agents": [{ id: "node/a+b", name: "工作站", status: "online" }],
      "/api/policies": [{ synced: true }, { synced: false }],
      "/api/tasks?limit=200": [task(1, "success", 1), task(2, "failed", 2), task(3, "running", 3), task(4, "failed", 25)],
    });
    const summary = await screen.findByRole("link", { name: /近 24 小时任务.*成功/ });
    expect(within(summary).getByText("3")).toBeInTheDocument();
    expect(within(summary).getAllByText("1")).toHaveLength(3);
    expect(await screen.findByText("1 待同步")).toBeInTheDocument();
    expect(await screen.findByRole("link", { name: /工作站.*已完成/ })).toHaveAttribute("href", "/tasks?agent_id=node%2Fa%2Bb");
  });

  it("接口失败时不显示虚假的空记录或正常状态", async () => {
    renderDashboard({ "/ready": new Error("offline"), "/api/tasks?limit=200": new Error("offline") });
    expect(await screen.findByText("状态未知")).toBeInTheDocument();
    expect(await screen.findByRole("alert")).toHaveTextContent("部分数据未能更新");
    expect(screen.queryByText("暂无任务记录")).not.toBeInTheDocument();
    expect(screen.queryByText("系统正常")).not.toBeInTheDocument();
  });
});
