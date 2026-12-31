export interface AgentRequest {
  id: string;
  operation: string;
  summary: string;
  status: "pending" | "approved" | "done" | "failed" | "denied" | "expired";
  client: string;
  /** Asked every time, whatever window is open. */
  confirm: boolean;
  createdAt: string;
  expiresAt: string;
  method: string;
  path: string;
  query: string;
  merge: boolean;
  ip: string;
  body?: unknown;
  httpStatus?: number;
  result?: unknown;
}

export interface AgentConnection {
  id: string;
  client: string;
  projects: string[] | null;
  logs: boolean;
  createdAt: string;
  lastUsedAt: string;
  lastIp: string;
  windowUntil: string | null;
}

export const requestTone = {
  pending: "warn",
  approved: "info",
  done: "ok",
  failed: "bad",
  denied: "neutral",
  expired: "neutral",
} as const;

export const when = (at: string) => new Date(at).toLocaleString();
