import { Link } from "@tanstack/react-router";
import {
  ArchiveRestore,
  Database as DatabaseIcon,
  Globe,
  Plus,
} from "lucide-react";
import { bytes } from "@/lib/nodes";
import {
  dbUrl,
  healthTone,
  useDatabases,
  type Database,
} from "@/lib/databases";
import { PageHeader } from "@/ui/PageHeader";
import { Panel } from "@/ui/Panel";
import { StatTile } from "@/ui/StatTile";
import { DataTable, type Column } from "@/ui/DataTable";
import { EmptyState } from "@/ui/EmptyState";
import { Alert, Button, StatusBadge } from "@/ui/controls";
import { Meter } from "@/ui/Meter";
import { fmtRate, NetRates } from "@/entities/usage";
import { cn, gap, stack } from "@/ui/cn";
import { ApiError } from "@/lib/api";

export const fmtOps = (v: number) =>
  v >= 1000 ? `${(v / 1000).toFixed(1)}k` : v.toFixed(v > 0 && v < 10 ? 1 : 0);

/** Table of databases, used by the Databases page and a project's tab. */
export function DatabasesTable({
  items,
  loading,
  showProject = true,
}: {
  items: Database[];
  loading?: boolean;
  showProject?: boolean;
}) {
  const columns: Column<Database>[] = [
    {
      header: "Database",
      cell: (d) => {
        const open = d.public.enabled && d.public.available;
        return (
          <div className="flex flex-col py-0.5">
            <Link
              to={dbUrl(d) as string}
              className="hover:text-accent font-medium"
            >
              {d.name}
            </Link>
            <span className="text-faint flex items-center gap-1 font-mono">
              {open && (
                <span title="Public TLS endpoint">
                  <Globe className="text-accent size-3" />
                </span>
              )}
              {open
                ? `${d.public.host}:${d.public.port}`
                : `${d.host}:${d.port}`}
            </span>
          </div>
        );
      },
    },
    ...(showProject
      ? [
          {
            header: "Owner",
            cell: (d: Database) =>
              d.standalone ? (
                <span className="text-muted">standalone</span>
              ) : (
                <Link
                  to={`/projects/${d.project}/${d.environment}` as string}
                  className="hover:text-accent"
                >
                  {d.project} / {d.environment}
                </Link>
              ),
          },
        ]
      : []),
    {
      header: "Health",
      cell: (d) => (
        <div className="flex flex-col items-start py-0.5">
          <StatusBadge tone={healthTone[d.health]}>{d.health}</StatusBadge>
          <span className="text-faint">
            {d.state.replicas} replica{d.state.replicas === 1 ? "" : "s"} (
            {d.spec.replicas.min}–{d.spec.replicas.max})
          </span>
        </div>
      ),
    },
    {
      header: "Memory",
      cell: (d) => (
        <Meter
          className="min-w-44"
          value={
            d.usage.maxMemoryBytes
              ? (100 * d.usage.usedMemoryBytes) / d.usage.maxMemoryBytes
              : 0
          }
          label={`${bytes(d.usage.usedMemoryBytes)} / ${d.state.memoryMiB} MiB`}
        />
      ),
    },
    { header: "CPU", cell: (d) => `${d.usage.cpuPercent.toFixed(1)}%` },
    {
      header: "Connections",
      cell: (d) => (
        <span className="tabular-nums">
          {d.usage.clients}
          {d.usage.maxClients > 0 && (
            <span className="text-faint"> / {d.usage.maxClients}</span>
          )}
        </span>
      ),
    },
    {
      header: "Queries/s",
      cell: (d) => fmtOps(d.usage.opsPerSec),
    },
    {
      header: "Network",
      cell: (d) => (
        <NetRates
          rx={d.usage.netInBytesPerSec}
          tx={d.usage.netOutBytesPerSec}
        />
      ),
    },
    {
      header: "Data",
      className: "w-full",
      cell: (d) =>
        d.engine === "postgres"
          ? bytes(d.usage.sizeBytes)
          : `${d.usage.keys.toLocaleString()} keys`,
    },
  ];
  return (
    <DataTable
      columns={columns}
      rows={items}
      rowKey={(d) => d.id}
      empty={
        loading ? null : (
          <EmptyState icon={DatabaseIcon} title="No databases yet">
            Managed databases, standalone or in a project: Valkey
            (Redis-compatible) with failover, autoscaled memory and read
            replicas, and an optional public TLS endpoint.
          </EmptyState>
        )
      }
    />
  );
}

/** Every managed database, standalone and in projects (Phase 12). */
export function DatabasesPage() {
  const { data = [], isLoading, error } = useDatabases();
  const newTo: string = "/databases/new";
  const publicCount = data.filter((d) => d.public.enabled).length;
  const healthy = data.filter((d) => d.health === "healthy").length;
  const total = (f: (u: Database["usage"]) => number) =>
    data.reduce((n, d) => n + f(d.usage), 0);
  return (
    <div className={cn("flex flex-col", stack)}>
      <PageHeader
        crumbs={["Databases"]}
        title="Databases"
        actions={
          <div className="flex items-center gap-2">
            <Link to={"/databases/restore-archive" as string}>
              <Button>
                <ArchiveRestore className="size-3.5" /> Restore from another
                server
              </Button>
            </Link>
            <Link to={newTo}>
              <Button variant="primary">
                <Plus className="size-3.5" /> New database
              </Button>
            </Link>
          </div>
        }
      />
      {error && (
        <Alert tone="warn">
          {error instanceof ApiError
            ? error.message
            : "Could not load databases"}
        </Alert>
      )}
      <div
        className={cn("grid grid-cols-2 md:grid-cols-3 xl:grid-cols-6", gap)}
      >
        <StatTile
          label="Databases"
          value={data.length ? `${healthy}/${data.length}` : 0}
          tone={
            data.length && healthy < data.length
              ? "warn"
              : healthy
                ? "ok"
                : undefined
          }
          hint={`healthy · ${publicCount} public`}
        />
        <StatTile
          label="Memory used"
          value={bytes(total((u) => u.usedMemoryBytes))}
        />
        <StatTile
          label="CPU"
          value={total((u) => u.cpuPercent).toFixed(1)}
          unit="%"
          hint="100% = one core"
        />
        <StatTile
          label="Connections"
          value={total((u) => u.clients)}
          hint="open now"
        />
        <StatTile
          label="Queries"
          value={fmtOps(total((u) => u.opsPerSec))}
          unit="/s"
        />
        <StatTile
          label="Network in"
          value={fmtRate(total((u) => u.netInBytesPerSec))}
          hint={`out ${fmtRate(total((u) => u.netOutBytesPerSec))}`}
        />
      </div>
      <Panel title={`Databases (${data.length})`}>
        <DatabasesTable items={data} loading={isLoading} />
      </Panel>
    </div>
  );
}
