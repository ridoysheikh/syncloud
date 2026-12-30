import { queryOptions, useQuery } from "@tanstack/react-query";
import { api } from "@/lib/api";
import { CONTROLLER_NODE } from "@/lib/nodes";

export type ControllerRole = "leader" | "standby" | "witness";

export interface Controller {
  node: string;
  role: ControllerRole;
  connected: boolean;
  zone: string;
  /** A standby's copy of the database, and how far it lags. */
  copy: boolean;
  behindBytes: number;
  /** On the standby the metrics and logs are copied to: from when it has them. */
  historySince?: string;
}

export interface Controllers {
  controllers: Controller[];
  automatic: boolean;
  missing: string[];
  notes: string[];
}

export const controllersQuery = queryOptions({
  queryKey: ["controllers"],
  queryFn: () => api<Controllers>("GET", "/controllers"),
  refetchInterval: 5_000,
});

/** Each controller's role by node name (empty without the permission to see it). */
export function useControllerRoles(): Map<string, ControllerRole> {
  const { data } = useQuery({ ...controllersQuery, refetchInterval: 60_000, retry: false });
  return new Map((data?.controllers ?? []).map((c) => [c.node, c.role]));
}

/** The server the leading controller runs on. */
export function useLeaderNode() {
  const roles = useControllerRoles();
  return [...roles].find(([, role]) => role === "leader")?.[0] ?? CONTROLLER_NODE;
}
