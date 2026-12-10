import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { api } from "@/lib/api";
import { useProjects, serviceUrl } from "@/lib/workloads";
import { dbUrl } from "@/lib/databases";
import { formatBytes } from "@/modules/projects/MetricsPanel";
import { fmtMs, fmtRps } from "@/modules/traffic/Traffic";
import { Panel } from "@/ui/Panel";
import { DataTable, type Column } from "@/ui/DataTable";
import { Segmented } from "@/ui/choice";

interface Usage {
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
}

interface Figures {
  tasks: number;
  desired: number;
  cpu: number;
  memoryBytes: number;
  rps: number;
  errors5xx: number;
  p95Ms: number;
  bytesOut: number;
}

interface ProjectRow extends Figures {
  name: string;
  services: number;
  databases: number;
}

const zero = (): Figures => ({
  tasks: 0,
  desired: 0,
  cpu: 0,
  memoryBytes: 0,
  rps: 0,
  errors5xx: 0,
  p95Ms: 0,
  bytesOut: 0,
});

/** A figure with its share of the cluster's total behind it. */
function Share({ value, total, text }: { value: number; total: number; text: string }) {
  const share = total > 0 ? Math.round((100 * value) / total) : 0;
  return (
    <div className="flex min-w-28 flex-col gap-0.5">
      <span>
        {text} <span className="text-faint">{share}%</span>
      </span>
      <span className="bg-hover h-1 overflow-hidden rounded-full">
        <span className="bg-accent block h-full" style={{ width: `${share}%` }} />
      </span>
    </div>
  );
}

function figureColumns<T extends Figures>(total: Figures, traffic: boolean): Column<T>[] {
  return [
    {
      header: "Tasks",
      cell: (r) => (
        <span className={r.tasks < r.desired ? "text-warn" : undefined}>
          {r.tasks}/{r.desired}
        </span>
      ),
    },
    { header: "CPU", cell: (r) => <Share value={r.cpu} total={total.cpu} text={`${r.cpu.toFixed(2)} cores`} /> },
    {
      header: "Memory",
      cell: (r) => <Share value={r.memoryBytes} total={total.memoryBytes} text={formatBytes(r.memoryBytes)} />,
    },
    { header: "Requests/s", cell: (r) => (traffic ? <Share value={r.rps} total={total.rps} text={fmtRps(r.rps)} /> : "—") },
    {
      header: "5xx/s",
      cell: (r) => (traffic ? <span className={r.errors5xx > 0 ? "text-bad" : undefined}>{fmtRps(r.errors5xx)}</span> : "—"),
    },
    { header: "Slowest p95", cell: (r) => (traffic ? fmtMs(r.p95Ms) : "—") },
    { header: "Sent", className: "w-full", cell: (r) => (traffic ? `${formatBytes(r.bytesOut)}/s` : "—") },
  ];
}

const resourceUrl = (u: Usage) =>
  u.kind === "service" ? serviceUrl(u) : dbUrl(u);

/** Which project, service or database uses how much, right now. */
export function UsageMatrix() {
  const [view, setView] = useState<"project" | "resource">("project");
  const { data: projects = [] } = useProjects();
  const { data } = useQuery({
    queryKey: ["usage", "live"],
    queryFn: () => api<{ items: Usage[]; traffic: boolean }>("GET", "/usage/projects"),
    refetchInterval: 10_000,
    retry: false,
  });
  if (!data) return null;

  const total = zero();
  const byProject = new Map<string, ProjectRow>(
    projects.map((p) => [p.name, { name: p.name, services: 0, databases: 0, ...zero() }]),
  );
  for (const u of data.items) {
    let row = byProject.get(u.project);
    if (!row) {
      // Standalone databases belong to no project.
      row = { name: u.project, services: 0, databases: 0, ...zero() };
      byProject.set(u.project, row);
    }
    if (u.kind === "service") row.services++;
    else row.databases++;
    for (const f of [row, total]) {
      f.tasks += u.tasks;
      f.desired += u.desired;
      f.cpu += u.cpu;
      f.memoryBytes += u.memoryBytes;
      f.rps += u.rps;
      f.errors5xx += u.errors5xx;
      f.bytesOut += u.bytesOut;
      f.p95Ms = Math.max(f.p95Ms, u.p95Ms);
    }
  }
  const rows = [...byProject.values()].sort((a, b) => b.memoryBytes - a.memoryBytes);

  return (
    <Panel
      title="Usage by project (now)"
      flush
      actions={
        <Segmented
          label="Group by"
          size="sm"
          value={view}
          onChange={setView}
          options={[
            { value: "project", label: "Projects" },
            { value: "resource", label: "Services & databases" },
          ]}
        />
      }
    >
      {view === "project" ? (
        <DataTable
          rows={rows}
          rowKey={(r) => r.name}
          empty={<p className="text-muted p-3 text-xs">No projects yet.</p>}
          columns={[
            {
              header: "Project",
              cell: (r) =>
                r.name ? (
                  <Link to={`/projects/${r.name}` as string} className="text-accent font-medium hover:underline">
                    {r.name}
                  </Link>
                ) : (
                  <span className="text-muted">standalone</span>
                ),
            },
            { header: "Services", cell: (r) => r.services },
            { header: "Databases", cell: (r) => r.databases },
            ...figureColumns<ProjectRow>(total, data.traffic),
          ]}
        />
      ) : (
        <DataTable
          rows={data.items}
          rowKey={(r) => r.id}
          empty={<p className="text-muted p-3 text-xs">Nothing deployed yet.</p>}
          columns={[
            {
              header: "Name",
              cell: (u) => (
                <Link to={resourceUrl(u) as string} className="text-accent font-medium hover:underline">
                  {u.project ? `${u.project}/${u.environment}/${u.name}` : u.name}
                </Link>
              ),
            },
            { header: "Kind", cell: (u) => u.kind },
            ...figureColumns<Usage>(total, data.traffic),
          ]}
        />
      )}
    </Panel>
  );
}
