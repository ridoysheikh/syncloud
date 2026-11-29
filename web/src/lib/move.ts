import { queryOptions } from "@tanstack/react-query";
import { api } from "./api";

export interface Move {
  id: string;
  state: "waiting" | "copying" | "preparing" | "ready" | "committed" | "failed" | "cancelled";
  createdAt?: string;
  expiresAt?: string;
  address?: string;
  step?: string;
  problem?: string;
  newStep?: string;
  newProblem?: string;
}

export interface MoveView {
  /** null when none was ever started. */
  move: Move | null;
  /** What stands in the way of a move; empty while one is open. */
  checks: { problems: string[]; warnings: string[] };
}

export const moveOpen = (m?: Move | null) => !!m && ["waiting", "copying", "preparing", "ready"].includes(m.state);

export const moveQuery = queryOptions({
  queryKey: ["cluster-move"],
  queryFn: () => api<MoveView>("GET", "/cluster-move"),
  // Quickly while one is under way, rarely otherwise.
  refetchInterval: (q) => (moveOpen(q.state.data?.move) ? 3_000 : 60_000),
  retry: false,
});
