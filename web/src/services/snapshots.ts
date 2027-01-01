import { RestoreAccepted, RestoreRequest, Snapshot, SnapshotBrowseResponse, SnapshotRefreshResponse } from "@/types/snapshot";
import { apiGet, apiPost, requestWithStatus } from "./http";

type ApiSnapshot = Partial<Snapshot> & Pick<Snapshot, "paths">;

export async function listSnapshots(agentId: string): Promise<Snapshot[]> {
  const snapshots = await apiGet<ApiSnapshot[]>(`/api/agents/${agentId}/snapshots`);
  return snapshots.map((snapshot) => ({
    ...snapshot,
    id: snapshot.snapshot_id || snapshot.id || "",
    time: snapshot.time || snapshot.timestamp || "",
  }));
}

export async function refreshSnapshots(agentId: string): Promise<SnapshotRefreshResponse> {
  const { status, data } = await requestWithStatus<SnapshotRefreshResponse>(
    `/api/agents/${agentId}/snapshots/refresh`, { method: "POST" },
  );
  return { ...data, queued: status === 202 || data.queued === true || data.message === "snapshot refresh queued" };
}

export const restoreSnapshot = (agentId: string, body: RestoreRequest) => apiPost<RestoreAccepted>(`/api/agents/${agentId}/restore`, body);
export const browseSnapshot = (agentId: string, body: { snapshot_id: string; path?: string }) => apiPost<SnapshotBrowseResponse>(`/api/agents/${agentId}/snapshot-browse`, body);
