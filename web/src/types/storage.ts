export interface StorageConfig {
  id: string;
  name: string;
  rclone_type: string;
  rclone_config: Record<string, string>;
  created_at: string;
  updated_at: string;
}

export interface StorageInput {
  name: string;
  rclone_type: string;
  rclone_config: Record<string, string>;
}

export interface StorageTestOptions {
  verify_write?: boolean;
}

export type StorageTestInput = Pick<StorageInput, "rclone_type" | "rclone_config"> & StorageTestOptions;
