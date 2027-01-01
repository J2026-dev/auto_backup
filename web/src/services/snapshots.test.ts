import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { checkAuth } from "./auth";
import { browseSnapshot, listSnapshots, refreshSnapshots, restoreSnapshot } from "./snapshots";

beforeEach(async () => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(Response.json({ authenticated: true, csrf_token: "csrf" })));
  await checkAuth();
});

afterEach(() => vi.unstubAllGlobals());

describe("snapshot service", () => {
  it("recognizes a 202 even without a queued flag or English message", async () => {
    const data = { command_id: "cmd", message_id: "msg" };
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(Response.json({ ok: true, data }, { status: 202 })));
    await expect(refreshSnapshots("agent-1")).resolves.toEqual({ ...data, queued: true });
  });

  it("accepts synchronous refresh and preserves snapshot metadata and restore IDs", async () => {
    const snapshot = { snapshot_id: "snap", timestamp: "2026-01-02T00:00:00Z", paths: null, hostname: "host", username: "root", size: 512 };
    vi.stubGlobal("fetch", vi.fn()
      .mockResolvedValueOnce(Response.json({ ok: true, data: { count: 1, snapshots: [snapshot] } }))
      .mockResolvedValueOnce(Response.json([snapshot])));
    await expect(refreshSnapshots("agent-1")).resolves.toMatchObject({ queued: false, count: 1 });
    await expect(listSnapshots("agent-1")).resolves.toEqual([{ ...snapshot, id: "snap", time: snapshot.timestamp }]);
  });

  it("sends selective restore include paths", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ ok: true, data: { message_id: "msg-1" } }), { status: 200 }),
    );
    vi.stubGlobal("fetch", fetchMock);

    await expect(restoreSnapshot("agent-1", {
      snapshot_id: "snap-1",
      target_path: "/restore",
      include_paths: ["etc/config.yml"],
    })).resolves.toEqual({ message_id: "msg-1" });

    expect(fetchMock).toHaveBeenCalledWith("/api/agents/agent-1/restore", expect.objectContaining({
      body: JSON.stringify({
        snapshot_id: "snap-1",
        target_path: "/restore",
        include_paths: ["etc/config.yml"],
      }),
      method: "POST",
    }));
  });

  it("browses a snapshot file listing", async () => {
    const response = {
      snapshot_id: "snap-1",
      entries: [{ path: "etc", type: "dir", size: 0, mtime: "2026-05-22T00:00:00Z" }],
    };
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ ok: true, data: response }), { status: 200 }),
    );
    vi.stubGlobal("fetch", fetchMock);

    await expect(browseSnapshot("agent-1", { snapshot_id: "snap-1" })).resolves.toEqual(response);

    expect(fetchMock).toHaveBeenCalledWith("/api/agents/agent-1/snapshot-browse", expect.objectContaining({
      body: JSON.stringify({ snapshot_id: "snap-1" }),
      method: "POST",
    }));
  });
});
