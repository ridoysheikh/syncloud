import type { ReactNode } from "react";
import { NodePicker } from "@/entities/nodes";
import { RegionSection, type RegionForm } from "./RegionFields";
import { LostServerSection } from "./LostServer";
import { useS3Buckets, useS3Endpoints } from "@/lib/pg";
import { Field, Input } from "@/ui/controls";
import { ChoiceField } from "@/ui/choice";
import { FormSection } from "@/ui/Panel";
import {
  PgAddonsField,
  PgParamsField,
  PgReplicationField,
  usePgCatalog,
} from "./pg/Config";
import {
  CapacityFit,
  MemoryModeField,
  CountSelect,
  SizeSelect,
  type Form,
  type SetFn,
} from "./NewDatabaseWizard";
import { Select } from "@/ui/select";

/** Capacity of a PostgreSQL cluster: member size, replicas, durability. */
export function PgCapacityStep({
  f,
  set,
}: {
  f: Pick<Form, "memMin" | "repMin" | "cpu" | "pg" | "memoryMode">;
  set: SetFn;
}) {
  return (
    <>
      <FormSection title="Each member">
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <Field
            label="Memory"
            hint="Postgres is tuned from it: shared_buffers 25%, effective_cache_size 75%, max_connections."
          >
            <SizeSelect value={f.memMin} onChange={(v) => set("memMin", v)} />
          </Field>
          <Field label="CPU (cores)">
            <Input
              type="number"
              step="0.25"
              min={0.05}
              presets={[0.25, 0.5, 1, 2, 4]} value={f.cpu}
              onChange={(e) => set("cpu", e.target.value)}
              className="max-w-40"
            />
          </Field>
        </div>
        <MemoryModeField
          value={f.memoryMode}
          onChange={(v) => set("memoryMode", v)}
        />
        <CapacityFit mem={f.memMin} members={1 + f.repMin} />
      </FormSection>
      <FormSection title="Replicas and failover">
        <ChoiceField label="Read replicas">
          <div>
            <CountSelect
              value={f.repMin}
              onChange={(v) => {
                set("repMin", v);
                const r = f.pg.replication;
                if (v === 0 && r.mode !== "async")
                  set("pg", { ...f.pg, replication: { ...r, mode: "async" } });
                else if (r.syncReplicas > Math.max(1, v))
                  set("pg", {
                    ...f.pg,
                    replication: { ...r, syncReplicas: Math.max(1, v) },
                  });
              }}
            />
          </div>
        </ChoiceField>
        <p className="text-faint">
          {f.repMin === 0
            ? "One server, no failover: if its node goes down the database is down until it returns."
            : "Replicas stream from the primary on other nodes and serve the read-only endpoint. Patroni promotes the most up-to-date replica within about 30 seconds if the primary fails, even while the controller is down."}
        </p>
        <PgReplicationField
          value={f.pg.replication}
          onChange={(v) => set("pg", { ...f.pg, replication: v })}
          replicas={f.repMin}
        />
      </FormSection>
    </>
  );
}

/** Add-ons, parameters, backups and where members run. */
export function PgDataStep({
  f,
  set,
  backups,
  config,
  children,
}: {
  f: Pick<Form, "nodes" | "name" | "restoreAfterMinutes" | keyof RegionForm> &
    Partial<Pick<Form, "backupEndpoint" | "backupBucket" | "pg">>;
  set: SetFn;
  /** Offer WAL-G backups (the wizard; afterwards they live on the Backups tab). */
  backups?: boolean;
  /** Offer add-ons and parameters (the wizard; afterwards on the Configuration tab). */
  config?: boolean;
  /** More settings of the database itself, under its group. */
  children?: ReactNode;
}) {
  const catalog = usePgCatalog();
  const pg = f.pg;
  const endpoints = useS3Endpoints();
  const buckets = useS3Buckets(f.backupEndpoint ?? "");
  return (
    <>
      <FormSection title="Database">
        <p className="text-muted">
          A database{" "}
          <code className="text-fg font-mono">
            {(f.name || "NAME").replace(/-/g, "_")}
          </code>{" "}
          owned by the user <code className="text-fg font-mono">app</code> is
          created. Data lives on node-local volumes with page checksums.
        </p>
        {children}
      </FormSection>
      {config && pg && (
        <>
          <FormSection title="Add-ons">
            <PgAddonsField
              addons={catalog.addons}
              value={pg.extensions}
              onChange={(v) => {
                // Parameters of a disabled add-on go with it.
                const params = Object.fromEntries(
                  Object.entries(pg.parameters).filter(([k]) => {
                    const a = catalog.params.find((p) => p.name === k)?.addon;
                    return !a || v.includes(a);
                  }),
                );
                set("pg", { ...pg, extensions: v, parameters: params });
              }}
            />
          </FormSection>
          <FormSection title="Parameters (optional)">
            <p className="text-muted">
              The platform tunes memory settings from the member size; set only
              what you need. Everything here can be changed later on the
              Configuration tab.
            </p>
            <PgParamsField
              catalog={catalog.params}
              value={pg.parameters}
              onChange={(v) => set("pg", { ...pg, parameters: v })}
              addons={pg.extensions}
            />
          </FormSection>
        </>
      )}
      {backups && (
        <FormSection title="Backups and point-in-time recovery">
          <p className="text-muted">
            WAL-G archives every change to S3 within a minute and takes a daily
            base backup, encrypted; any moment of the last 7 days can be
            restored into a new database. Schedule and retention can be changed
            later on the Backups tab.
          </p>
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <Field label="S3 endpoint">
              <Select
                value={f.backupEndpoint ?? ""}
                onChange={(v) => {
                  set("backupEndpoint", v);
                  set("backupBucket", "");
                }}
                className="w-full"
              >
                <option value="">Off</option>
                {(endpoints.data ?? []).map((e) => (
                  <option key={e.id} value={e.name}>
                    {e.name} — {e.url}
                  </option>
                ))}
              </Select>
            </Field>
            {f.backupEndpoint && (
              <Field label="Bucket">
                <Select
                  value={f.backupBucket ?? ""}
                  onChange={(v) => set("backupBucket", v)}
                  className="w-full"
                >
                  <option value="">choose…</option>
                  {(buckets.data ?? []).map((b) => (
                    <option key={b.name}>{b.name}</option>
                  ))}
                </Select>
              </Field>
            )}
          </div>
          {endpoints.data?.length === 0 && (
            <p className="text-faint">
              No S3 endpoint is registered yet; add one under Storage.
            </p>
          )}
        </FormSection>
      )}
      <FormSection
        title="Nodes"
        description="Optional: keep members on some nodes. Members always go on different nodes."
      >
        <NodePicker value={f.nodes} onChange={(v) => set("nodes", v)} />
      </FormSection>
      <RegionSection
        value={f}
        onChange={(patch) =>
          (Object.keys(patch) as (keyof RegionForm)[]).forEach((k) =>
            set(k, patch[k] as never),
          )
        }
      />
      <LostServerSection
        engine="postgres"
        value={f.restoreAfterMinutes}
        onChange={(v) => set("restoreAfterMinutes", v)}
      />
    </>
  );
}
