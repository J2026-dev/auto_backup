export interface Snapshot {
  id: string;
  time: string;
  snapshot_id?: string;
  timestamp?: string;
  paths: string[] | null;
  hostname?: string;
  username?: string;
  size?: number;
  tags?: string[];
}

export interface SnapshotRefreshResponse {
  queued?: boolean;
  count?: number;
  snapshots?: Snapshot[];
  message_id?: string;
  command_id?: string;
  message?: string;
}

export interface RestoreRequest {
  snapshot_id: string;
  target_path: string;
  include_paths?: string[];
}

export interface RestoreAccepted {
  message_id: string;
  command_id?: string;
  message?: string;
}

export interface SnapshotFileEntry {
  path: string;
  type: "file" | "dir";
  size: number;
  mtime: string;
}

export interface SnapshotBrowseResponse {
  snapshot_id: string;
  entries: SnapshotFileEntry[];
  error?: string;
}
