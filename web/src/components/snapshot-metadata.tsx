import type { Snapshot } from "@/types/snapshot";
import { formatBytes } from "@/pages/tasks/tasks-page";

export function SnapshotMetadata({ snapshot }: { snapshot: Snapshot }) {
  const { hostname, username, tags, size } = snapshot;
  return (
    <div className="space-y-1 text-xs text-muted-foreground">
      <div>{hostname || "—"} / {username || "—"}</div>
      <div>大小：{size != null && size >= 0 ? formatBytes(size) : "—"}</div>
      {!!tags?.length && <div>标签：{tags.join(", ")}</div>}
    </div>
  );
}
