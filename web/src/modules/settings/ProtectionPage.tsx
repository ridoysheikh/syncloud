import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { api } from "@/lib/api";
import { since } from "@/lib/nodes";
import { PageHeader } from "@/ui/PageHeader";
import { Panel } from "@/ui/Panel";
import { DataTable } from "@/ui/DataTable";
import { Alert, StatusBadge } from "@/ui/controls";
import { cn, stack } from "@/ui/cn";
import type { BackupSettings } from "@/lib/backups";
import { CarryPanel } from "./CarryPanel";

interface ProtectionItem {
  kind: "controller" | "postgres" | "valkey" | "gitserver" | "registry";
  id?: string;
  name: string;
  owner?: string;
  state: "protected" | "at-risk" | "not-needed";
  reason?: string;
  location?: string;
  lastBackup?: string;
}

const kinds: Record<ProtectionItem["kind"], string> = {
  controller: "Platform",
  postgres: "PostgreSQL",
  valkey: "Valkey",
  gitserver: "Git server",
  registry: "Registry",
};

const tones = { protected: "ok", "at-risk": "bad", "not-needed": "neutral" } as const;
const labels = { protected: "protected", "at-risk": "at risk", "not-needed": "not needed" } as const;

/** What is backed up to the recovery storage, and what is at risk (Phase 29b). */
export function ProtectionPage() {
  const { data, error } = useQuery({
    queryKey: ["backups", "protection"],
    queryFn: () => api<{ items: ProtectionItem[]; carry?: BackupSettings["carry"] }>("GET", "/backups/protection"),
    refetchInterval: 30_000,
  });
  const items = data?.items ?? [];
  const atRisk = items.filter((i) => i.state === "at-risk").length;
  return (
    <div className={cn("flex flex-col", stack)}>
      <PageHeader
        title="Disaster recovery"
        status={data && <StatusBadge tone={atRisk ? "bad" : "ok"}>{atRisk ? `${atRisk} at risk` : "all protected"}</StatusBadge>}
      />
      {error && <Alert>{error.message}</Alert>}
      <Alert tone="info">
        Everything is backed up to the recovery storage by itself once it is set up under{" "}
        <Link to={"/settings/backups" as string} className="underline">
          Backups
        </Link>
        . Metrics and log history are not backed up.
      </Alert>
      <Panel title="What holds data">
        <DataTable
          rows={items}
          rowKey={(i) => `${i.kind}/${i.id ?? ""}`}
          columns={[
            { header: "Kind", cell: (i: ProtectionItem) => kinds[i.kind] },
            {
              header: "Name",
              cell: (i: ProtectionItem) => (
                <>
                  {i.name}
                  {i.owner && <span className="text-faint"> · {i.owner}</span>}
                </>
              ),
            },
            { header: "State", cell: (i: ProtectionItem) => <StatusBadge tone={tones[i.state]}>{labels[i.state]}</StatusBadge> },
            { header: "Last backup", cell: (i: ProtectionItem) => (i.lastBackup ? since(i.lastBackup) : "—") },
            {
              header: "Why / where",
              cell: (i: ProtectionItem) => <span className={i.state === "at-risk" ? "text-fg" : "text-muted"}>{i.reason || i.location}</span>,
            },
          ]}
        />
      </Panel>
      {data?.carry && <CarryPanel carry={data.carry} />}
    </div>
  );
}
