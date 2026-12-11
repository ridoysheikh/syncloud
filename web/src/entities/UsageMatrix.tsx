import { useState } from "react";
import { Link } from "@tanstack/react-router";
import { useProjects, serviceUrl } from "@/lib/workloads";
import { dbUrl } from "@/lib/databases";
import { formatBytes } from "@/modules/projects/MetricsPanel";
import { fmtMs, fmtRps } from "@/modules/traffic/Traffic";
import { Panel } from "@/ui/Panel";
import { DataTable, type Column } from "@/ui/DataTable";
import { Segmented } from "@/ui/choice";
import {
  addFigures,
  NetRates,
  noFigures as zero,
  useUsage,
  type Figures,
  type Usage,
} from "@/entities/usage";

interface ProjectRow extends Figures {
  name: string;
  services: number;
  databases: number;
}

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
    {
      header: "Requests/s",
      cell: (r) =>
        traffic ? (
          <>
            <Share value={r.rps} total={total.rps} text={fmtRps(r.rps)} />
            {r.errors5xx > 0 && <span className="text-bad">{fmtRps(r.errors5xx)} 5xx</span>}
          </>
        ) : (
          "—"
        ),
    },
    { header: "Slowest p95", cell: (r) => (traffic ? fmtMs(r.p95Ms) : "—") },
    { header: "Network", cell: (r) => <NetRates rx={r.netInBytesPerSec} tx={r.netOutBytesPerSec} /> },
    { header: "DB connections", cell: (r) => r.connections },
    { header: "DB queries/s", className: "w-full", cell: (r) => fmtRps(r.queriesPerSec) },
  ];
}

const resourceUrl = (u: Usage) =>
  u.kind === "service" ? serviceUrl(u) : dbUrl(u);

/** Which project, service or database uses how much, right now. */
export function UsageMatrix() {
  const [view, setView] = useState<"project" | "resource">("project");
  const { data: projects = [] } = useProjects();
  const { data } = useUsage();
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
    addFigures(row, u);
    addFigures(total, u);
  }
  const rows = [...byProject.values()].sort((a, b) => b.memoryBytes - a.memoryBytes);

  return (
    <Panel
      title="Usage by project (now)"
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
          empty={<p className="text-muted py-2 pl-1 text-xs">No projects yet.</p>}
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
          empty={<p className="text-muted py-2 pl-1 text-xs">Nothing deployed yet.</p>}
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
