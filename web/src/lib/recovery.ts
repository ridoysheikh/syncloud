import { queryOptions } from "@tanstack/react-query";
import { api } from "./api";

export interface RecoveryItem {
  kind: "database" | "gitserver" | "image" | "service";
  id: string;
  name: string;
  /** lost: the storage holds nothing to bring it back from. */
  state: "waiting" | "recovering" | "verifying" | "done" | "failed" | "lost";
  detail?: string;
  attempts?: number;
  retryAt?: string;
  recoveredTo?: string;
}

export interface Recovery {
  active: boolean;
  drill?: boolean;
  phase: string;
  source: string;
  startedAt: string;
  finishedAt?: string;
  backupAt: string;
  problem?: string;
  dnsChanged?: string[];
  manual?: string[];
  items?: RecoveryItem[];
  /** Set for a planned move to this server. */
  move?: { from: string; switchedAt?: string; cancelled?: boolean };
}

export interface RecoveryView {
  /** null when this cluster was never recovered. */
  recovery: Recovery | null;
  /** Why this controller writes nothing outside, when it does not. */
  standby?: string;
}

export const recoveryQuery = queryOptions({
  queryKey: ["recovery"],
  queryFn: () => api<RecoveryView>("GET", "/cluster-restore"),
  // Quickly while it runs, rarely otherwise.
  refetchInterval: (q) => (q.state.data?.recovery && !q.state.data.recovery.finishedAt ? 5_000 : 60_000),
  retry: false,
});
