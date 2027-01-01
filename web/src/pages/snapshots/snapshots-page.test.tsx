import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ComponentProps } from "react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { SnapshotTreeBrowser } from "@/components/snapshot-tree-browser";
import { listAgents } from "@/services/agents";
import { listPolicies } from "@/services/policies";
import { getCommand } from "@/services/commands";
import { listSnapshots, refreshSnapshots, restoreSnapshot } from "@/services/snapshots";
import { listStorage } from "@/services/storage";
import { SnapshotsPage } from "./snapshots-page";

vi.mock("@/services/commands", () => ({ getCommand: vi.fn() }));

vi.mock("@/services/agents", () => ({
  listAgents: vi.fn(),
}));

vi.mock("@/services/policies", () => ({
  listPolicies: vi.fn(),
}));

vi.mock("@/services/storage", () => ({
  listStorage: vi.fn(),
}));

vi.mock("@/services/snapshots", () => ({
  listSnapshots: vi.fn(),
  refreshSnapshots: vi.fn(),
  restoreSnapshot: vi.fn(),
}));

vi.mock("@/components/snapshot-tree-browser", () => ({
  SnapshotTreeBrowser: vi.fn(({ onSelectedPathsChange }: ComponentProps<typeof SnapshotTreeBrowser>) => (
    <button
      type="button"
      onClick={() => onSelectedPathsChange(["/data/docs", "/data/docs/readme.md"])}
    >
      选择测试路径
    </button>
  )),
}));

beforeAll(() => {
  class ResizeObserverMock {
    observe() {}
    unobserve() {}
    disconnect() {}
  }

  vi.stubGlobal("ResizeObserver", ResizeObserverMock);
});

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

describe("SnapshotsPage", () => {
  it.each(["succeeded", "failed", "timeout"] as const)("tracks queued commands until %s without treating acceptance as success", async (status) => {
    const user = userEvent.setup();
    vi.mocked(listAgents).mockResolvedValue([]);
    vi.mocked(listPolicies).mockResolvedValue([]);
    vi.mocked(listStorage).mockResolvedValue([]);
    vi.mocked(listSnapshots).mockResolvedValue([{
      id: "abc", time: "2026-05-22T00:00:00Z", paths: null, hostname: "host", username: "root", size: 1536,
    }]);
    vi.mocked(refreshSnapshots).mockResolvedValue({ command_id: "cmd", message_id: "msg", queued: true });
    const command = {
      id: "cmd", message_id: "msg", agent_id: "agent-1", type: "snapshot_list_req", attempts: 1,
      created_at: "2026-05-22T00:00:00Z", updated_at: "2026-05-22T00:00:00Z",
    } as const;
    vi.mocked(getCommand).mockResolvedValueOnce({ ...command, status: "pending" }).mockResolvedValue({ ...command, status });
    const client = renderPage();
    expect(await screen.findByText("host / root")).toBeInTheDocument();
    expect(screen.getByText(/1.5 KB/)).toBeInTheDocument();
    const refresh = screen.getByTitle("请求 Agent 刷新快照列表");
    await user.click(refresh);
    expect(await screen.findByText(/快照刷新已排队/)).toBeInTheDocument();
    expect(refresh).toBeDisabled();
    expect(screen.getByText("Command ID: cmd")).toBeInTheDocument();
    expect(screen.getByText("Message ID: msg")).toBeInTheDocument();
    await waitFor(() => expect(getCommand).toHaveBeenCalledWith("cmd"));
    expect(listSnapshots).toHaveBeenCalledTimes(1);
    await act(async () => { await client.refetchQueries({ queryKey: ["snapshot-command"] }); });
    await waitFor(() => expect(refresh).toBeEnabled());
    expect(listSnapshots).toHaveBeenCalledTimes(status === "succeeded" ? 2 : 1);
  });

  it("passes selected snapshot paths to restore requests", async () => {
    const user = userEvent.setup();
    vi.mocked(listAgents).mockResolvedValue([{
      id: "agent-1",
      name: "node-1",
      status: "online",
      last_seen: "2026-05-22T00:00:00Z",
      version: "0.1.0",
      hostname: "node-1",
      os: "linux",
      arch: "amd64",
      created_at: "2026-05-22T00:00:00Z",
    }]);
    vi.mocked(listPolicies).mockResolvedValue([]);
    vi.mocked(listStorage).mockResolvedValue([]);
    vi.mocked(listSnapshots).mockResolvedValue([{
      id: "snap-1",
      time: "2026-05-22T00:00:00Z",
      paths: ["/data"],
      hostname: "node-1",
      username: "root",
    }]);
    vi.mocked(restoreSnapshot).mockResolvedValue({ message_id: "msg-1", message: "restore queued" });

    renderPage();

    await user.click(await screen.findByRole("button", { name: /恢复/ }));
    expect(screen.getByText("选择测试路径")).toBeInTheDocument();

    const target = screen.getByLabelText("目标路径");
    const confirm = screen.getByRole("checkbox", { name: /确认恢复/ });
    expect(target).toHaveValue("");
    await user.type(target, "/");
    await user.click(confirm);
    expect(screen.getByRole("button", { name: "恢复全部" })).toBeDisabled();
    await user.type(target, "restore/new");
    expect(confirm).not.toBeChecked();
    await user.click(confirm);
    await user.click(screen.getByRole("button", { name: "选择测试路径" }));
    expect(confirm).not.toBeChecked();
    expect(screen.getByRole("button", { name: "恢复选中的 2 项" })).toBeInTheDocument();

    await user.click(screen.getByRole("checkbox", { name: /确认恢复/ }));
    await user.click(screen.getByRole("button", { name: "恢复选中的 2 项" }));

    expect(await screen.findByText(/等待 Agent 接收/)).toBeInTheDocument();
    expect(restoreSnapshot).toHaveBeenCalledWith("agent-1", {
      snapshot_id: "snap-1",
      target_path: "/restore/new",
      include_paths: ["/data/docs", "/data/docs/readme.md"],
    });
  });
});

function renderPage() {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  });

  render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={["/snapshots?agent_id=agent-1"]}>
        <SnapshotsPage />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return queryClient;
}
