import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import userEvent from "@testing-library/user-event";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import { NodesPage } from "./nodes-page";

vi.mock("@tanstack/react-query", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@tanstack/react-query")>();
  return {
    ...actual,
    useQuery: vi.fn(actual.useQuery),
  };
});

const onlineAgent = {
  id: "agent-1",
  name: "ARM64-Node",
  status: "online",
  last_seen_at: "2026-05-21T07:48:34Z",
  system_info: "{\"hostname\":\"arm-host\",\"os\":\"linux\",\"arch\":\"arm64\"}",
  created_at: "2026-05-21T05:17:11Z",
};

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("NodesPage", () => {
  it("displays each registration token only in its dialog and requires explicit rotation", async () => {
    Element.prototype.hasPointerCapture ??= () => false;
    Element.prototype.setPointerCapture ??= vi.fn();
    Element.prototype.releasePointerCapture ??= vi.fn();
    Element.prototype.scrollIntoView ??= vi.fn();
    const user = userEvent.setup();
    const client = newTestQueryClient();
    const writes: string[] = [];
    const fetchMock = vi.fn(async (path: string, init: RequestInit) => {
      if (path === "/api/auth/check") return apiResponse({ authenticated: true, csrf_token: "csrf" });
      if (init.method === "POST") {
        writes.push(path);
        return apiResponse({ id: onlineAgent.id, enroll_token: writes.length === 1 ? "ek_first" : "ek_second" });
      }
      return apiResponse([onlineAgent]);
    });
    vi.stubGlobal("fetch", fetchMock);
    render(<QueryClientProvider client={client}><MemoryRouter><NodesPage /></MemoryRouter></QueryClientProvider>);
    await user.click(screen.getByRole("button", { name: "添加节点" }));
    await user.type(screen.getByPlaceholderText(/^节点名称/), onlineAgent.name);
    await user.click(screen.getByRole("button", { name: "生成安装 Token" }));
    expect(await screen.findByText(/ek_first/)).toBeInTheDocument();
    expect(screen.getByText(/仅显示一次/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "关闭" }));
    await waitFor(() => expect(screen.queryByText(/ek_first/)).not.toBeInTheDocument());
    const row = await screen.findByRole("row", { name: /ARM64-Node/ });
    await user.click(within(row).getByRole("button"));
    expect(screen.queryByRole("menuitem", { name: "安装指令" })).not.toBeInTheDocument();
    await user.click(await screen.findByRole("menuitem", { name: /重新生成 Token/ }));
    expect(await screen.findByText(/断开旧连接/)).toBeInTheDocument();
    expect(writes).toEqual(["/api/agents"]);
    await user.click(screen.getByRole("button", { name: "重新生成" }));
    expect(await screen.findByText(/ek_second/)).toBeInTheDocument();
    expect(writes).toEqual(["/api/agents", "/api/agents/agent-1/regenerate-token"]);
    expect(fetchMock.mock.calls.some(([path]) => path.includes("install-token"))).toBe(false);
    expect(client.getMutationCache().getAll().map((mutation) => mutation.state.data)).not.toContainEqual(
      expect.objectContaining({ enroll_token: expect.any(String) }),
    );
  });

  it("polls agent status so the page can show offline and reconnect changes", async () => {
    const fetchMock = vi.fn().mockResolvedValue(apiResponse([onlineAgent]));
    vi.stubGlobal("fetch", fetchMock);

    render(
      <QueryClientProvider client={newTestQueryClient()}>
        <MemoryRouter>
          <NodesPage />
        </MemoryRouter>
      </QueryClientProvider>,
    );

    const row = await screen.findByRole("row", { name: /ARM64-Node/ });
    expect(within(row).getByText("在线")).toBeInTheDocument();

    const agentsQuery = vi.mocked(useQuery).mock.calls.find(([options]) => {
      return Array.isArray(options.queryKey) && options.queryKey[0] === "agents";
    });
    expect(agentsQuery?.[0]).toMatchObject({ refetchInterval: 10000 });
  });
});

function newTestQueryClient() {
  return new QueryClient({
    defaultOptions: {
      queries: {
        retry: false,
      },
    },
  });
}

function apiResponse(data: unknown) {
  return new Response(JSON.stringify({ ok: true, data }), { status: 200 });
}
