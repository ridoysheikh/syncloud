import { useQuery } from "@tanstack/react-query";
import { api } from "@/lib/api";
import { formatBytes } from "@/modules/projects/MetricsPanel";

/** What one service or database is using now (GET /usage/projects). */
export interface Usage {
  kind: "service" | "database";
  id: string;
  project: string;
  environment: string;
  name: string;
  tasks: number;
  desired: number;
  cpu: number;
  memoryBytes: number;
  rps: number;
  errors5xx: number;
  p95Ms: number;
  bytesOut: number;
  netInBytesPerSec: number;
  netOutBytesPerSec: number;
  diskReadBytesPerSec: number;
  diskWriteBytesPerSec: number;
  connections: number;
  queriesPerSec: number;
}

export type Figures = Omit<
  Usage,
  "kind" | "id" | "project" | "environment" | "name"
>;

export const noFigures = (): Figures => ({
  tasks: 0,
  desired: 0,
  cpu: 0,
  memoryBytes: 0,
  rps: 0,
  errors5xx: 0,
  p95Ms: 0,
  bytesOut: 0,
  netInBytesPerSec: 0,
  netOutBytesPerSec: 0,
  diskReadBytesPerSec: 0,
  diskWriteBytesPerSec: 0,
  connections: 0,
  queriesPerSec: 0,
});

/** Adds u into total (p95 is the slowest, the rest add up). */
export function addFigures(total: Figures, u: Figures) {
  for (const k of Object.keys(noFigures()) as (keyof Figures)[]) {
    total[k] =
      k === "p95Ms" ? Math.max(total[k], u[k] ?? 0) : total[k] + (u[k] ?? 0);
  }
}

export const sumFigures = (items: Figures[]) => {
  const total = noFigures();
  for (const u of items) addFigures(total, u);
  return total;
};

export function useUsage() {
  return useQuery({
    queryKey: ["usage", "live"],
    queryFn: () =>
      api<{ items: Usage[]; traffic: boolean }>("GET", "/usage/projects"),
    refetchInterval: 10_000,
    retry: false,
  });
}

export const fmtRate = (v: number) => `${formatBytes(v)}/s`;

/** Traffic received and sent, per second. */
export function NetRates({ rx, tx }: { rx: number; tx: number }) {
  return (
    <span className="whitespace-nowrap tabular-nums">
      <span className="text-faint">↓</span> {fmtRate(rx)}{" "}
      <span className="text-faint">↑</span> {fmtRate(tx)}
    </span>
  );
}
