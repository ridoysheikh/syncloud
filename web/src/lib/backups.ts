import { queryOptions } from "@tanstack/react-query";
import { api } from "./api";

export interface BackupConfig {
  /** A registered S3 connection: its keys are read at every backup. */
  endpointId?: string;
  endpointName?: string;
  endpoint: string;
  region: string;
  bucket: string;
  prefix: string;
  accessKeyId: string;
  secretAccessKey?: string;
  intervalMinutes: number;
  retain: number;
  /** Also the newest backup of each of the last N days (-1 none). */
  retainDays?: number;
}

export interface BackupStatus {
  lastRunAt: string | null;
  lastSuccessAt: string | null;
  lastError: string;
  lastObject: string;
  lastSize: number;
}

export interface BackupSettings {
  configured: boolean;
  config: BackupConfig | null;
  status: BackupStatus;
  /** When the recovery key was made or last rotated; the key is never served. */
  recoveryKeySetAt: string | null;
  /** The storage is on this cluster, so it is lost with it. */
  insideCluster: boolean;
  /** Why this controller writes nothing outside, when it does not. */
  standby?: string;
  /** What to keep off the servers, with the secret and the recovery key. */
  carry?: {
    url: string;
    region?: string;
    bucket: string;
    prefix?: string;
    accessKeyId: string;
  };
}

export const backupQuery = queryOptions({
  queryKey: ["backups", "config"],
  queryFn: () => api<BackupSettings>("GET", "/backups/config"),
  staleTime: 60_000,
});
