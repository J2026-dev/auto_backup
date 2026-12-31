import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { listAgents, backupNow } from "@/services/agents";
import { createPolicy, deletePolicy, listPolicies, updatePolicy } from "@/services/policies";
import { listStorage } from "@/services/storage";
import { ApiError } from "@/services/http";
import type { Agent } from "@/types/agent";
import type { BackupPolicy } from "@/types/policy";
import { PoliciesPage } from "./policies-page";

vi.mock("@/services/agents", () => ({
  backupNow: vi.fn(),
  listAgents: vi.fn(),
}));

vi.mock("@/services/policies", () => ({
  createPolicy: vi.fn(),
  deletePolicy: vi.fn(),
  listPolicies: vi.fn(),
  updatePolicy: vi.fn(),
}));

vi.mock("@/services/storage", () => ({
  listStorage: vi.fn(),
}));

vi.mock("@/components/directory-browser", () => ({
  DirectoryBrowser: () => null,
}));

beforeAll(() => {
  if (!Element.prototype.hasPointerCapture) {
    Element.prototype.hasPointerCapture = vi.fn(() => false);
  }
  if (!Element.prototype.setPointerCapture) {
    Element.prototype.setPointerCapture = vi.fn();
  }
  if (!Element.prototype.releasePointerCapture) {
    Element.prototype.releasePointerCapture = vi.fn();
  }
  if (!Element.prototype.scrollIntoView) {
    Element.prototype.scrollIntoView = vi.fn();
  }
});

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

const node: Agent = {
  id: "agent-1", name: "node-1", status: "online", last_seen: "", version: "",
  hostname: "", os: "", arch: "", created_at: "2026-05-25T00:00:00Z",
};
const secondNode: Agent = { ...node, id: "agent-2", name: "node-2", status: "offline" };

async function chooseNode(user: ReturnType<typeof userEvent.setup>) {
  const trigger = screen.getByLabelText("选择节点");
  await waitFor(() => expect(trigger).toBeEnabled());
  await user.click(trigger);
  await user.click(await screen.findByRole("option", { name: node.name }));
}

describe("PoliciesPage rclone form state", () => {
  it("resets WebDAV rclone defaults after successful create", async () => {
    const user = userEvent.setup();
    vi.mocked(listPolicies).mockResolvedValue([]);
    vi.mocked(listAgents).mockResolvedValue([node]);
    vi.mocked(listStorage).mockResolvedValue([
      {
        id: "storage-webdav",
        name: "WebDAV Store",
        rclone_type: "webdav",
        rclone_config: {},
        created_at: "2026-05-25T00:00:00Z",
        updated_at: "2026-05-25T00:00:00Z",
      },
    ]);
    vi.mocked(createPolicy).mockResolvedValue({
      id: "policy-1",
      agent_id: node.id,
      storage_id: "storage-webdav",
      repo_path: "auto_backup/agent-1",
      backup_dirs: ["/data"],
      exclude_patterns: [],
      schedule: "0 2 * * *",
      retention: {},
      timeout_hours: 6,
      synced: false,
      created_at: "2026-05-25T00:00:00Z",
      updated_at: "2026-05-25T00:00:00Z",
    });
    vi.mocked(updatePolicy).mockResolvedValue({} as never);
    vi.mocked(deletePolicy).mockResolvedValue({} as never);
    vi.mocked(backupNow).mockResolvedValue({ command_id: "cmd-1", message_id: "msg-1" });

    render(
      <QueryClientProvider client={newTestQueryClient()}>
        <PoliciesPage />
      </QueryClientProvider>,
    );

    await user.click(await screen.findByRole("button", { name: "添加策略" }));
    expect(await screen.findByLabelText("并发传输数")).toHaveValue("2");
    expect(screen.getByLabelText("选择存储")).toHaveTextContent("WebDAV Store");
    await chooseNode(user);
    await user.type(screen.getByLabelText("备份目录"), "/data");
    expect(screen.getByLabelText("仓库子路径")).toHaveAccessibleDescription(/auto_backup\/agent-1/);
    await user.click(screen.getByRole("button", { name: "清空传输参数" }));
    expect(screen.getByLabelText("并发传输数")).toHaveValue("");
    await user.click(screen.getByRole("button", { name: "提交策略" }));
    await waitFor(() => expect(createPolicy).toHaveBeenCalledTimes(1));
    expect(vi.mocked(createPolicy).mock.calls[0][0]).toMatchObject({ storage_id: "storage-webdav", rclone_args: {}, repo_path: "" });
    await waitFor(() => expect(screen.queryByRole("form")).not.toBeInTheDocument());

    await user.click(screen.getByRole("button", { name: "添加策略" }));
    expect(await screen.findByLabelText("并发传输数")).toHaveValue("2");
  });

  it("submits the configured timeout hours", async () => {
    const user = userEvent.setup();
    vi.mocked(listPolicies).mockResolvedValue([]);
    vi.mocked(listAgents).mockResolvedValue([node]);
    vi.mocked(listStorage).mockResolvedValue([
      {
        id: "storage-1",
        name: "S3 Store",
        rclone_type: "s3",
        rclone_config: {},
        created_at: "2026-05-25T00:00:00Z",
        updated_at: "2026-05-25T00:00:00Z",
      },
    ]);
    vi.mocked(createPolicy).mockResolvedValue({
      id: "policy-1",
      agent_id: "agent-1",
      storage_id: "storage-1",
      repo_path: "auto_backup/agent-1",
      backup_dirs: ["/data"],
      exclude_patterns: [],
      schedule: "0 2 * * *",
      retention: {},
      timeout_hours: 12,
      synced: false,
      created_at: "2026-05-25T00:00:00Z",
      updated_at: "2026-05-25T00:00:00Z",
    });
    vi.mocked(updatePolicy).mockResolvedValue({} as never);
    vi.mocked(deletePolicy).mockResolvedValue({} as never);
    vi.mocked(backupNow).mockResolvedValue({ command_id: "cmd-1", message_id: "msg-1" });

    render(
      <QueryClientProvider client={newTestQueryClient()}>
        <PoliciesPage />
      </QueryClientProvider>,
    );

    await user.click(await screen.findByRole("button", { name: "添加策略" }));
    await chooseNode(user);
    await user.click(screen.getAllByRole("combobox")[1]);
    await user.click(await screen.findByRole("option", { name: "S3 Store" }));
    await user.type(screen.getByRole("textbox", { name: "备份目录" }), "/data");
    fireEvent.change(screen.getByLabelText("任务超时（小时）"), { target: { value: "0" } });
    expect(screen.getByRole("button", { name: "提交策略" })).toBeDisabled();
    await user.clear(screen.getByLabelText("任务超时（小时）"));
    await user.type(screen.getByLabelText("任务超时（小时）"), "12");
    fireEvent.submit(screen.getByRole("form", { name: "备份策略表单" }));

    await waitFor(() => expect(createPolicy).toHaveBeenCalledTimes(1));
    expect(vi.mocked(createPolicy).mock.calls[0][0]).toEqual(expect.objectContaining({ timeout_hours: 12 }));
  });
});

function newTestQueryClient() {
  return new QueryClient({
    defaultOptions: {
      mutations: {
        retry: false,
      },
      queries: {
        retry: false,
      },
    },
  });
}

const dav = {
  id: "dav", name: "Cloud", rclone_type: "webdav", rclone_config: {},
  created_at: "2026-05-25T00:00:00Z", updated_at: "2026-05-25T00:00:00Z",
};

const existing: BackupPolicy = {
  id: "policy-1", agent_id: node.id, storage_id: dav.id, repo_path: "vaultfleet/team/node-1",
  backup_dirs: ["/saved"], exclude_patterns: [], schedule: "0 2 * * *", retention: { keep_last: 3 },
  synced: false, created_at: dav.created_at, updated_at: dav.updated_at,
};

function renderPolicies(agents: Agent[] = [node]) {
  vi.mocked(listStorage).mockResolvedValue([{ ...dav, id: "s3", name: "Bucket", rclone_type: "s3" }, dav]);
  vi.mocked(listAgents).mockResolvedValue(agents);
  render(<QueryClientProvider client={newTestQueryClient()}><PoliciesPage /></QueryClientProvider>);
  return userEvent.setup();
}

it("replaces only automatic WebDAV parameters when switching storage and rejects unsafe paths", async () => {
  vi.mocked(listPolicies).mockResolvedValue([]);
  vi.mocked(createPolicy).mockResolvedValue({} as never);
  const user = renderPolicies();
  await user.click(screen.getByRole("button", { name: "添加策略" }));
  expect(await screen.findByLabelText("请求超时")).toHaveValue("10m0s");
  await chooseNode(user);
  await user.type(screen.getByLabelText("备份目录"), "/etc");
  const path = screen.getByLabelText("仓库子路径");
  fireEvent.change(path, { target: { value: "../wrong" } });
  expect(screen.getByRole("button", { name: "提交策略" })).toBeDisabled();
  fireEvent.submit(screen.getByRole("form"));
  expect(createPolicy).not.toHaveBeenCalled();
  fireEvent.change(path, { target: { value: "vaultfleet/team/node" } });
  expect(path).toHaveAccessibleDescription(/仓库路径：vaultfleet\/team\/node/);
  fireEvent.change(screen.getByLabelText("并发传输数"), { target: { value: "6" } });
  await user.click(screen.getByLabelText("选择存储"));
  expect((await screen.findAllByRole("option"))[0]).toHaveTextContent("Cloud");
  await user.click(screen.getByRole("option", { name: "Bucket" }));
  expect(screen.getByLabelText("并发传输数")).toHaveValue("6");
  expect(screen.getByLabelText("请求超时")).toHaveValue("");
  await user.click(screen.getByRole("button", { name: "提交策略" }));
  await waitFor(() => expect(createPolicy).toHaveBeenCalledTimes(1));
  expect(vi.mocked(createPolicy).mock.calls[0][0]).toMatchObject({
    storage_id: "s3", repo_path: "vaultfleet/team/node", rclone_args: { transfers: "6" },
  });
  expect(vi.mocked(createPolicy).mock.calls[0][0].rclone_args).toEqual({ transfers: "6" });
});

it("shows the exact existing path and never submits it or adds missing defaults on update", async () => {
  vi.mocked(listPolicies).mockResolvedValue([{
    id: "existing", agent_id: "node", storage_id: "dav", repo_path: "legacy/team",
    backup_dirs: ["/data"], exclude_patterns: [], schedule: "0 2 * * *", retention: { keep_last: 1 },
    synced: false, rclone_args: { timeout: "11m" }, created_at: dav.created_at, updated_at: dav.updated_at,
  }]);
  vi.mocked(updatePolicy).mockResolvedValue({} as never);
  const user = renderPolicies();
  await user.click(await screen.findByRole("button", { name: "legacy/team 操作" }));
  await user.click(await screen.findByRole("menuitem", { name: "编辑" }));
  expect(screen.getByLabelText("仓库子路径")).toBeDisabled();
  expect(screen.getByLabelText("仓库子路径")).toHaveValue("legacy/team");
  expect(screen.getByLabelText("并发传输数")).toHaveValue("");
  await user.click(screen.getByRole("button", { name: "提交策略" }));
  await waitFor(() => expect(updatePolicy).toHaveBeenCalledTimes(1));
  const [id, body] = vi.mocked(updatePolicy).mock.calls[0];
  expect(id).toBe("existing");
  expect(body).not.toHaveProperty("repo_path");
  expect(body).not.toHaveProperty("restic_password");
  expect(body.rclone_args).toEqual({ timeout: "11m" });
});

describe("one policy per node", () => {
  it("disables assigned nodes even when unsynced, and accepts multiline paths on a free offline node", async () => {
    vi.mocked(listPolicies).mockResolvedValue([existing]);
    vi.mocked(createPolicy).mockResolvedValue({ ...existing, id: "policy-2", agent_id: secondNode.id });
    const user = renderPolicies([node, secondNode]);
    await user.click(screen.getByRole("button", { name: "添加策略" }));
    const trigger = screen.getByLabelText("选择节点");
    await waitFor(() => expect(trigger).toBeEnabled());
    expect(trigger).toHaveAccessibleDescription(/每个节点只能有一条备份策略/);
    await user.click(trigger);
    expect(await screen.findByRole("option", { name: /node-1.*已有策略/ })).toHaveAttribute("aria-disabled", "true");
    await user.click(screen.getByRole("option", { name: "node-2" }));
    expect(screen.getByText(/节点离线/)).toBeVisible();
    expect(screen.getByRole("button", { name: "提交策略" })).toBeDisabled();
    const password = screen.getByLabelText(/Restic 仓库密码/);
    expect(password).toHaveAccessibleDescription(/无密码模式.*无需密码即可恢复数据/);
    const path = screen.getByLabelText("仓库子路径");
    await user.type(path, "team/node-2");
    expect(path).toHaveAccessibleDescription(/auto_backup\/team\/node-2/);
    const dirs = screen.getByLabelText("备份目录");
    await user.type(dirs, "/etc{Enter}");
    expect(dirs).toHaveValue("/etc\n");
    await user.type(dirs, "/srv/my data{Enter}{Enter}/etc");
    await user.click(screen.getByRole("button", { name: "提交策略" }));
    await waitFor(() => expect(createPolicy).toHaveBeenCalledTimes(1));
    expect(vi.mocked(createPolicy).mock.calls[0][0]).toMatchObject({
      agent_id: secondNode.id, backup_dirs: ["/etc", "/srv/my data"],
      restic_password: "", repo_path: "auto_backup/team/node-2",
    });
  });

  it("guides a fully assigned installation to edit without creating or changing the repository", async () => {
    vi.mocked(listPolicies).mockResolvedValue([existing]);
    vi.mocked(updatePolicy).mockResolvedValue(existing);
    const user = renderPolicies();
    await user.click(screen.getByRole("button", { name: "添加策略" }));
    expect(await screen.findByText(/所有节点均已有策略/)).toBeVisible();
    expect(screen.getByLabelText("选择节点")).toBeDisabled();
    expect(screen.getByRole("button", { name: "提交策略" })).toBeDisabled();
    fireEvent.submit(screen.getByRole("form"));
    await user.click(screen.getByRole("button", { name: /编辑已有策略.*node-1/ }));
    expect(screen.getByRole("heading", { name: "编辑策略" })).toBeVisible();
    expect(screen.getByLabelText("选择节点")).toBeDisabled();
    expect(screen.getByLabelText("选择节点")).toHaveTextContent("node-1");
    expect(screen.getByLabelText("选择存储")).toBeDisabled();
    expect(screen.getByLabelText("仓库子路径")).toHaveValue(existing.repo_path);
    expect(screen.queryByLabelText(/Restic 仓库密码/)).not.toBeInTheDocument();
    expect(screen.getByLabelText("备份目录")).toHaveValue("/saved");
    const keepLast = screen.getByLabelText("保留最近副本");
    await user.clear(keepLast);
    expect(screen.getByRole("alert")).toHaveTextContent(/至少保留一个快照/);
    expect(screen.getByRole("button", { name: "提交策略" })).toBeDisabled();
    await user.type(keepLast, "5");
    await user.click(screen.getByRole("button", { name: "提交策略" }));
    await waitFor(() => expect(updatePolicy).toHaveBeenCalledTimes(1));
    const [id, body] = vi.mocked(updatePolicy).mock.calls[0];
    expect(id).toBe(existing.id);
    expect(body.retention).toEqual({ keep_last: 5 });
    expect(body).not.toHaveProperty("agent_id");
    expect(body).not.toHaveProperty("repo_path");
    expect(body).not.toHaveProperty("restic_password");
    expect(createPolicy).not.toHaveBeenCalled();
  });

  it("opens the chosen saved policy when multiple nodes are assigned", async () => {
    vi.mocked(listPolicies).mockResolvedValue([
      existing, { ...existing, id: "policy-2", agent_id: secondNode.id, repo_path: "auto_backup/second" },
    ]);
    const user = renderPolicies([node, secondNode]);
    await user.click(screen.getByRole("button", { name: "添加策略" }));
    await user.click(await screen.findByRole("button", { name: "编辑已有策略" }));
    await user.click(await screen.findByRole("menuitem", { name: /node-2/ }));
    expect(screen.getByLabelText("选择节点")).toHaveTextContent("node-2");
    expect(screen.getByLabelText("仓库子路径")).toHaveValue("auto_backup/second");
    expect(createPolicy).not.toHaveBeenCalled();
  });

  it("keeps creation blocked when the policy list fails and lets the user retry", async () => {
    vi.mocked(listPolicies).mockRejectedValueOnce(new Error("unavailable")).mockResolvedValue([]);
    const user = renderPolicies();
    await user.click(screen.getByRole("button", { name: "添加策略" }));
    expect(await screen.findByText(/无法加载策略/)).toBeVisible();
    expect(screen.getByLabelText("选择节点")).toBeDisabled();
    expect(screen.getByRole("button", { name: "提交策略" })).toBeDisabled();
    await user.click(screen.getByRole("button", { name: "重新加载" }));
    await waitFor(() => expect(screen.getByLabelText("选择节点")).toBeEnabled());
    expect(listPolicies).toHaveBeenCalledTimes(2);
  });

  it("refreshes on a create conflict and blocks resubmission until the user switches to editing", async () => {
    vi.mocked(listPolicies).mockResolvedValueOnce([]).mockResolvedValue([existing]);
    vi.mocked(createPolicy).mockRejectedValueOnce(new ApiError("this agent already has a policy; edit it instead", 409, {}));
    const user = renderPolicies();
    await user.click(screen.getByRole("button", { name: "添加策略" }));
    await chooseNode(user);
    await user.type(screen.getByLabelText("备份目录"), "/draft");
    await user.click(screen.getByRole("button", { name: "提交策略" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(/该节点已有策略/);
    const edit = await screen.findByRole("button", { name: /编辑已有策略.*node-1/ });
    expect(listPolicies).toHaveBeenCalledTimes(2);
    expect(screen.getByRole("button", { name: "提交策略" })).toBeDisabled();
    fireEvent.submit(screen.getByRole("form"));
    await user.click(edit);
    expect(createPolicy).toHaveBeenCalledTimes(1);
    expect(screen.getByLabelText("备份目录")).toHaveValue("/saved");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "提交策略" })).toBeEnabled();
  });
});

it("rejects relative paths and whitespace-only passwords without trimming a real password", async () => {
  vi.mocked(listPolicies).mockResolvedValue([]);
  vi.mocked(createPolicy).mockResolvedValue(existing);
  const user = renderPolicies();
  await user.click(screen.getByRole("button", { name: "添加策略" }));
  await chooseNode(user);
  const dirs = screen.getByLabelText("备份目录");
  const password = screen.getByLabelText(/Restic 仓库密码/);
  const submit = screen.getByRole("button", { name: "提交策略" });
  fireEvent.change(dirs, { target: { value: "relative" } });
  expect(submit).toBeDisabled();
  expect(dirs).toHaveAttribute("aria-invalid", "true");
  fireEvent.change(dirs, { target: { value: "/data" } });
  fireEvent.change(password, { target: { value: "   " } });
  expect(password).toHaveAttribute("aria-invalid", "true");
  expect(submit).toBeDisabled();
  fireEvent.submit(screen.getByRole("form"));
  fireEvent.change(password, { target: { value: " test password " } });
  await user.click(submit);
  await waitFor(() => expect(createPolicy).toHaveBeenCalledTimes(1));
  expect(vi.mocked(createPolicy).mock.calls[0][0].restic_password).toBe(" test password ");
});

it("uses English policy and password guidance when the document language is English", async () => {
  const previousLanguage = document.documentElement.lang;
  try {
    document.documentElement.lang = "en-US";
    vi.mocked(listPolicies).mockResolvedValue([existing]);
    const user = renderPolicies();
    await user.click(screen.getByRole("button", { name: "Add policy" }));
    expect(await screen.findByText(/All nodes already have policies/)).toBeVisible();
    expect(screen.getByLabelText(/Restic repository password/)).toHaveAccessibleDescription(/without a password/);
    expect(screen.getByRole("button", { name: "Save policy" })).toBeDisabled();
    await user.click(screen.getByRole("button", { name: /Edit existing policy.*node-1/ }));
    expect(screen.getByRole("heading", { name: "Edit policy" })).toBeVisible();
  } finally {
    document.documentElement.lang = previousLanguage;
  }
});
