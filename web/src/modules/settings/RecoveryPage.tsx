import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "@/lib/api";
import { since } from "@/lib/nodes";
import { recoveryQuery, type RecoveryItem, type RecoveryView } from "@/lib/recovery";
import { PageHeader } from "@/ui/PageHeader";
import { Panel } from "@/ui/Panel";
import { DataTable } from "@/ui/DataTable";
import { Dialog } from "@/ui/Dialog";
import { Alert, Button, Field, Input, StatusBadge } from "@/ui/controls";
import { cn, stack } from "@/ui/cn";

const kinds: Record<RecoveryItem["kind"], string> = {
  database: "Database",
  gitserver: "Git server",
  image: "Image",
  service: "Service",
};

const tones = { waiting: "neutral", recovering: "info", verifying: "info", done: "ok", failed: "bad", lost: "bad" } as const;

/** How the recovery of this cluster on a new server is going (Phase 29c). */
export function RecoveryPage() {
  const { data, error } = useQuery(recoveryQuery);
  const [asked, setAsked] = useState<RecoveryItem | null>(null);
  const r = data?.recovery;
  const items = r?.items ?? [];
  const done = items.filter((i) => i.state === "done").length;
  const failed = items.filter((i) => i.state === "failed" || i.state === "lost").length;
  return (
    <div className={cn("flex flex-col", stack)}>
      <PageHeader
        title={r?.drill ? (r.move ? "Move to this server" : "Recovery drill") : "Recovery"}
        status={
          r && (
            <StatusBadge tone={failed ? "bad" : r.finishedAt ? "ok" : "info"}>
              {r.finishedAt ? "finished" : r.phase} · {done}/{items.length}
            </StatusBadge>
          )
        }
      />
      {error && <Alert>{error.message}</Alert>}
      {data?.standby && <Alert tone="warn">On standby: {data.standby}</Alert>}
      {data && !r && (
        <Alert tone="info">
          This cluster was never recovered. To rebuild it on a new server, run the installer there with <span className="font-mono">--restore</span>, the S3
          access and the recovery key.
        </Alert>
      )}
      {r?.drill && !r.move && <Alert tone="warn">A rehearsal: nothing outside this server is changed, and no service or job starts.</Alert>}
      {r?.drill && r.move && !r.move.cancelled && (
        <Alert tone="warn">
          Copying from <span className="font-mono">{r.move.from}</span>. This server takes the cluster over once everything below is verified. Cancel on the old
          server until then.
        </Alert>
      )}
      {r?.problem && <Alert>{r.problem}</Alert>}
      {r && (
        <Panel title={`From ${r.source}`}>
          <p className="text-muted mb-2 text-xs">
            The restored backup was made {since(r.backupAt)}; the recovery started {since(r.startedAt)}
            {r.finishedAt ? ` and finished ${since(r.finishedAt)}` : ""}.
          </p>
          <DataTable
            rows={items}
            rowKey={(i) => `${i.kind}/${i.id}`}
            columns={[
              { header: "Kind", cell: (i: RecoveryItem) => kinds[i.kind] },
              { header: "Name", cell: (i: RecoveryItem) => i.name },
              { header: "State", cell: (i: RecoveryItem) => <StatusBadge tone={tones[i.state]}>{i.state}</StatusBadge> },
              { header: "Data of", cell: (i: RecoveryItem) => (i.recoveredTo ? new Date(i.recoveredTo).toLocaleString() : "—") },
              { header: "Detail", cell: (i: RecoveryItem) => <span className={i.state === "failed" || i.state === "lost" ? "text-fg" : "text-muted"}>{i.detail}</span> },
              {
                header: "",
                cell: (i: RecoveryItem) =>
                  (i.state === "failed" || i.state === "lost") && !r.finishedAt ? (
                    <Button onClick={() => setAsked(i)} aria-label={`Try ${i.name} again`}>
                      Try again
                    </Button>
                  ) : null,
              },
            ]}
          />
        </Panel>
      )}
      {!!r?.manual?.length && (
        <Panel title="For you to do">
          <ul className="divide-line flex flex-col divide-y text-xs">
            {r.manual.map((m) => (
              <li key={m} className="py-1.5">{m}</li>
            ))}
          </ul>
        </Panel>
      )}
      {!!r?.dnsChanged?.length && (
        <Panel title="DNS records moved to this server">
          <ul className="divide-line flex flex-col divide-y font-mono text-xs">
            {r.dnsChanged.map((m) => (
              <li key={m} className="py-1.5">{m}</li>
            ))}
          </ul>
        </Panel>
      )}
      {asked && <RetryDialog item={asked} onClose={() => setAsked(null)} />}
    </div>
  );
}

function RetryDialog({ item, onClose }: { item: RecoveryItem; onClose: () => void }) {
  const queries = useQueryClient();
  const [to, setTo] = useState("");
  const retry = useMutation({
    mutationFn: () =>
      api<RecoveryView>("POST", `/cluster-restore/items/${encodeURIComponent(item.id)}/retry`, to ? { targetTime: new Date(to).toISOString() } : {}),
    onSuccess: (view) => {
      queries.setQueryData(recoveryQuery.queryKey, view);
      onClose();
    },
  });
  return (
    <Dialog
      open
      onClose={onClose}
      title={`Try ${item.name} again`}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button variant="primary" type="submit" form="retry-recovery" disabled={retry.isPending}>
            Try again
          </Button>
        </>
      }
    >
      <form
        id="retry-recovery"
        className="flex flex-col gap-2"
        onSubmit={(e) => {
          e.preventDefault();
          retry.mutate();
        }}
      >
        {retry.error && <Alert>{retry.error.message}</Alert>}
        <p className="text-muted text-xs">{item.detail}</p>
        {item.kind === "database" && (
          <Field
            label="Recover up to (PostgreSQL, optional)"
            hint="Leave empty for the latest state. An earlier moment loses what was written after it; SynCloud never does that without being asked."
          >
            <Input type="datetime-local" step={1} value={to} onChange={(e) => setTo(e.target.value)} />
          </Field>
        )}
      </form>
    </Dialog>
  );
}
