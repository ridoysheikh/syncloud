import { useEffect, useState } from "react";
import { Link, useNavigate } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Play } from "lucide-react";
import { api, ApiError } from "@/lib/api";
import { bytes } from "@/lib/nodes";
import { dbUrl, type Database, type ValkeyBackupSpec } from "@/lib/databases";
import { useS3Buckets, useS3Endpoints } from "@/lib/pg";
import { Panel } from "@/ui/Panel";
import { StatTile } from "@/ui/StatTile";
import { DataTable } from "@/ui/DataTable";
import { Alert, Button, Field, Input } from "@/ui/controls";
import { ChoiceField, Segmented } from "@/ui/choice";
import { Select } from "@/ui/select";
import { confirmAction } from "@/ui/dialogs";
import { cn, gap, stack } from "@/ui/cn";

interface Snapshot {
  name: string;
  size: number;
  createdAt: string;
}

interface SnapshotStatus {
  items: Snapshot[];
  off: boolean;
  location?: string;
  lastAt?: string;
  /** How soon a change is copied. */
  everySeconds?: number;
  error?: string;
  listError?: string;
}

const errText = (e: unknown) =>
  e instanceof ApiError ? e.message : "Request failed";

const fmt = (iso?: string) => (iso ? new Date(iso).toLocaleString() : "—");

const defaults: ValkeyBackupSpec = { everyHours: 6, keep: 28 };

/** Valkey snapshots: where they go, how often, and restoring one. */
export function ValkeyBackupsTab({ d, path }: { d: Database; path: string }) {
  const qc = useQueryClient();
  const key = ["valkey-backups", path];
  const status = useQuery({
    queryKey: key,
    queryFn: () => api<SnapshotStatus>("GET", `${path}/snapshots`),
    refetchInterval: 15_000,
  });
  const now = useMutation({
    mutationFn: () => api("POST", `${path}/snapshots`),
    onSettled: () => qc.invalidateQueries({ queryKey: key }),
  });
  const [from, setFrom] = useState<Snapshot | null>(null);
  const s = status.data;
  if (status.error) return <Alert>{errText(status.error)}</Alert>;
  if (!s) return <p className="text-faint text-xs">Loading…</p>;
  const settings = d.spec.backup ?? defaults;
  const cache = d.spec.persistence === "none";
  return (
    <div className={cn("flex flex-col", stack)}>
      {cache && (
        <Alert tone="warn">
          This database keeps its data in memory only (a cache), so no snapshots
          are taken on a schedule.
        </Alert>
      )}
      {s.error && <Alert>The last snapshot failed: {s.error}</Alert>}
      {s.listError && (
        <Alert>The snapshots cannot be read: {s.listError}</Alert>
      )}
      <div className={cn("grid grid-cols-2 md:grid-cols-4", gap)}>
        <StatTile
          label="Backups"
          value={s.off ? "Off" : cache ? "None" : "On"}
          tone={s.off ? "warn" : undefined}
          hint={s.location ?? "no storage set up"}
        />
        <StatTile label="Last snapshot" value={fmt(s.lastAt)} />
        <StatTile
          label="Changes copied within"
          value={
            s.everySeconds ? Math.round(s.everySeconds / 60) : "—"
          }
          unit={s.everySeconds ? "min" : undefined}
          hint="nothing is copied while nothing changes"
        />
        <StatTile
          label="Kept"
          value={s.items.length}
          hint={`the newest 12, and one per ${settings.everyHours} h`}
        />
      </div>
      <Settings d={d} path={path} onSaved={() => void status.refetch()} />
      <Panel
        title="Snapshots"
        actions={
          <Button
            disabled={s.off || now.isPending}
            onClick={() => now.mutate()}
          >
            <Play size={12} /> {now.isPending ? "Backing up…" : "Back up now"}
          </Button>
        }
      >
        <div className="flex flex-col gap-2">
          {now.error && <Alert>{errText(now.error)}</Alert>}
          {from && (
            <Restore d={d} snapshot={from} onClose={() => setFrom(null)} />
          )}
          <DataTable<Snapshot>
            rows={s.items}
            rowKey={(x) => x.name}
            empty={
              <p className="text-faint py-3 pl-1 text-xs">No snapshots yet.</p>
            }
            columns={[
              { header: "Taken", cell: (x) => fmt(x.createdAt) },
              {
                header: "Snapshot",
                cell: (x) => <span className="font-mono">{x.name}</span>,
              },
              { header: "Size", cell: (x) => bytes(x.size) },
              {
                header: "",
                className: "text-right",
                cell: (x) => (
                  <Button variant="ghost" onClick={() => setFrom(x)}>
                    Restore…
                  </Button>
                ),
              },
            ]}
          />
        </div>
      </Panel>
    </div>
  );
}

function Settings({
  d,
  path,
  onSaved,
}: {
  d: Database;
  path: string;
  onSaved: () => void;
}) {
  const qc = useQueryClient();
  const endpoints = useS3Endpoints();
  const current = d.spec.backup ?? defaults;
  const [f, setF] = useState<ValkeyBackupSpec>(current);
  const [own, setOwn] = useState(!!current.endpoint);
  const saved = JSON.stringify(current);
  useEffect(() => {
    const c = JSON.parse(saved) as ValkeyBackupSpec;
    setF(c);
    setOwn(!!c.endpoint);
  }, [saved]);
  const buckets = useS3Buckets(own ? (f.endpoint ?? "") : "");
  const save = useMutation({
    mutationFn: (off: boolean) =>
      api("PUT", path, {
        spec: {
          ...d.spec,
          backup: {
            off,
            everyHours: f.everyHours,
            keep: f.keep,
            ...(own ? { endpoint: f.endpoint, bucket: f.bucket } : {}),
          },
        },
      }),
    onSuccess: async () => {
      await qc.invalidateQueries({ queryKey: ["databases"] });
      onSaved();
    },
  });
  const incomplete = own && (!f.endpoint || !f.bucket);
  return (
    <Panel title="Backup settings">
      <form
        className="flex max-w-4xl flex-col gap-3 text-xs"
        onSubmit={(e) => {
          e.preventDefault();
          save.mutate(false);
        }}
      >
        <ChoiceField
          label="Store snapshots in"
          hint={
            own
              ? "A bucket of this database's own. Its S3 connection is part of the controller backup, so disaster recovery finds it."
              : "The recovery storage set under Settings → Backups."
          }
        >
          <div>
            <Segmented
              label="Snapshot destination"
              size="sm"
              value={own ? "own" : "recovery"}
              onChange={(v) => setOwn(v === "own")}
              options={[
                { value: "recovery", label: "Recovery storage" },
                { value: "own", label: "Another bucket" },
              ]}
            />
          </div>
        </ChoiceField>
        {own && endpoints.data?.length === 0 && (
          <Alert tone="warn">
            No S3 endpoint is registered yet.{" "}
            <Link to={"/storage/endpoints/new" as string} className="underline">
              Add one under Storage
            </Link>
            .
          </Alert>
        )}
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-4">
          {own && (
            <>
              <Field label="S3 endpoint">
                <Select
                  value={f.endpoint ?? ""}
                  onChange={(v) => setF({ ...f, endpoint: v, bucket: "" })}
                  className="w-full"
                >
                  <option value="">choose…</option>
                  {(endpoints.data ?? []).map((e) => (
                    <option key={e.id} value={e.id}>
                      {e.name} — {e.url}
                    </option>
                  ))}
                </Select>
              </Field>
              <Field
                label="Bucket"
                hint={
                  buckets.error
                    ? errText(buckets.error)
                    : "Create buckets under Storage."
                }
              >
                <Select
                  value={f.bucket ?? ""}
                  onChange={(v) => setF({ ...f, bucket: v })}
                  className="w-full"
                >
                  <option value="">choose…</option>
                  {(buckets.data ?? []).map((b) => (
                    <option key={b.name} value={b.name}>
                      {b.name}
                    </option>
                  ))}
                </Select>
              </Field>
            </>
          )}
          <Field label="Keep one older copy per (hours)">
            <Input
              type="number"
              min={1}
              max={168}
              unit="h" presets={[1, 6, 24]} value={f.everyHours}
              onChange={(e) =>
                setF({ ...f, everyHours: Number(e.target.value) })
              }
            />
          </Field>
          <Field label="Older copies to keep">
            <Input
              type="number"
              min={1}
              max={500}
              presets={[3, 7, 14, 30]} value={f.keep}
              onChange={(e) => setF({ ...f, keep: Number(e.target.value) })}
            />
          </Field>
        </div>
        {save.error && <Alert>{errText(save.error)}</Alert>}
        <div className="border-line flex flex-wrap items-center gap-2 border-t pt-3">
          <Button
            type="submit"
            variant="primary"
            disabled={save.isPending || incomplete}
          >
            {current.off ? "Turn on backups" : "Save"}
          </Button>
          {!current.off && (
            <>
              <span className="flex-1" />
              <Button
                type="button"
                variant="danger"
                disabled={save.isPending || incomplete}
                onClick={async () => {
                  if (
                    await confirmAction(
                      "Turn backups off? No new snapshots are taken. The ones taken so far stay, and you can restore them by hand; disaster recovery will not load them by itself.",
                    )
                  )
                    save.mutate(true);
                }}
              >
                Turn off
              </Button>
            </>
          )}
        </div>
      </form>
    </Panel>
  );
}

/** A snapshot loads into a new database, sized like its source. */
function Restore({
  d,
  snapshot,
  onClose,
}: {
  d: Database;
  snapshot: Snapshot;
  onClose: () => void;
}) {
  const qc = useQueryClient();
  const navigate = useNavigate();
  const [name, setName] = useState(`${d.name}-restore`.slice(0, 29));
  const create = useMutation({
    mutationFn: () => {
      // The new database gets the default backup settings.
      const { backup: _, ...spec } = d.spec;
      return api<Database>("POST", "/databases", {
        name,
        engine: d.engine,
        version: d.version,
        ...(d.standalone
          ? {}
          : { project: d.project, environment: d.environment }),
        spec,
        network: {
          access: d.network.access,
          public: { enabled: false, allow: [] },
        },
        snapshot: { from: d.name, name: snapshot.name },
      });
    },
    onSuccess: (created) => {
      void qc.invalidateQueries({ queryKey: ["databases"] });
      void navigate({ to: dbUrl(created) as string });
    },
  });
  return (
    <form
      className="border-line flex flex-col gap-2 border-b pb-3 text-xs"
      onSubmit={(e) => {
        e.preventDefault();
        create.mutate();
      }}
    >
      <p className="text-muted">
        Load <code className="font-mono">{snapshot.name}</code> into a new
        database with the same size and access list. {d.name} is not changed.
      </p>
      <div className="flex flex-wrap items-end gap-2">
        <Field label="New database's name">
          <Input value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        <Button
          type="submit"
          variant="primary"
          disabled={create.isPending || !name}
        >
          Create
        </Button>
        <Button type="button" variant="ghost" onClick={onClose}>
          Cancel
        </Button>
      </div>
      {create.error && <Alert>{errText(create.error)}</Alert>}
    </form>
  );
}
