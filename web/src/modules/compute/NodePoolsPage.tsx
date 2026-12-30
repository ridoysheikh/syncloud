import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { Cloud, Cpu, Globe, Layers, Pencil, Plus, Trash2 } from "lucide-react";
import { usePaged } from "@/lib/paged";
import { LoadMore } from "@/ui/LoadMore";
import { api, ApiError } from "@/lib/api";
import { PageHeader } from "@/ui/PageHeader";
import { FormSection, FormSections, Panel } from "@/ui/Panel";
import { CopyBox } from "@/ui/CopyBox";
import { DataTable } from "@/ui/DataTable";
import { EmptyState } from "@/ui/EmptyState";
import { Meter } from "@/ui/Meter";
import { Alert, Button, Field, IconButton, Input, StatusBadge, Toggle } from "@/ui/controls";
import { ChoiceField, Segmented } from "@/ui/choice";
import { NodeLink } from "@/entities/nodes";
import { cn, stack } from "@/ui/cn";
import { useLazyList } from "@/ui/paging";
import { FloatingIpsPanel, ProviderBalancersPanel } from "@/modules/compute/LinkedPanels";
import { confirmAction } from "@/ui/dialogs";
import { Combobox, Select } from "@/ui/select";
import { useRegions, useZones } from "@/lib/nodes";
import { REGION_LABELS, ZONE_LABELS } from "@/modules/suggest";

interface PoolSpec {
  regionLabel?: string;
  zoneLabel?: string;
  region?: string;
  type?: string;
  image?: string;
  sshKeys?: string[];
  nodeCpu?: number;
  nodeMemoryMiB?: number;
  autoscale: boolean;
  headroom?: number;
  scaleInBelow?: number;
  scaleInAfter?: number;
  pendingAfter?: number;
  maxStep?: number;
  joinTimeout?: number;
}
interface Pool {
  id: string;
  name: string;
  role: "worker" | "edge";
  provider: string;
  spec: PoolSpec;
  min: number;
  max: number;
  nodes: { id: string; name: string; status: string; reservedPercent: number; tasks: number; scaleInProtected: boolean; draining: boolean; address?: string }[];
  servers: { serverId: string; name: string; state: string; message?: string; createdAt: string }[];
  cpu: [number, number];
  memory: [number, number];
}
interface Provider {
  id: string;
  name: string;
  type: string;
  summary: string;
}

const errText = (e: unknown, f: string) => (e instanceof ApiError ? e.message : f);
const usePools = () =>
  useQuery({ queryKey: ["node-pools"], queryFn: async () => (await api<{ items: Pool[] }>("GET", "/node-pools")).items, refetchInterval: 5000 });
const useProviders = () =>
  useQuery({ queryKey: ["cloud-providers"], queryFn: async () => (await api<{ items: Provider[] }>("GET", "/cloud-providers")).items });

/** Compute › Node pools: manual and provider-backed pools, cluster autoscaling. */
export function NodePoolsPage() {
  const { data: pools = [], isLoading, error } = usePools();
  const { data: providers = [] } = useProviders();
  const lazy = useLazyList(pools);
  return (
    <div className={cn("flex flex-col", stack)}>
      <PageHeader
        crumbs={["Compute"]}
        title="Node pools"
        actions={
          <Link to={"/compute/node-pools/new" as string}>
            <Button variant="primary">
              <Plus className="size-3.5" /> New pool
            </Button>
          </Link>
        }
      />
      {error && <Alert tone="warn">{errText(error, "Unavailable")}</Alert>}
      {!isLoading && pools.length === 0 && <EmptyState icon={Layers} title="No node pools" />}
      {lazy.shown.map((p) => (
        <PoolPanel key={p.id || "default"} pool={p} />
      ))}
      {lazy.more}
      <FloatingIpsPanel providers={providers} />
      <ProviderBalancersPanel providers={providers} />
      <ProvidersPanel />
    </div>
  );
}

function PoolPanel({ pool: p }: { pool: Pool }) {
  const qc = useQueryClient();
  const [join, setJoin] = useState("");
  const events = usePaged<{ id: number; at: string; kind: string; message: string }>(["node-pools", p.name, "events"], `/node-pools/${p.name}/events`, {
    enabled: !!p.id,
    refetchInterval: 10_000,
  });
  const cmd = useMutation({ mutationFn: () => api<{ command: string }>("POST", `/node-pools/${p.name}/join-command`), onSuccess: (r) => setJoin(r.command) });
  const del = useMutation({ mutationFn: () => api("DELETE", `/node-pools/${p.name}`), onSuccess: () => qc.invalidateQueries({ queryKey: ["node-pools"] }) });
  const protect = useMutation({
    mutationFn: (n: Pool["nodes"][number]) => api("PUT", `/nodes/${n.id}/pool`, { pool: p.name, scaleInProtected: !n.scaleInProtected }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["node-pools"] }),
  });
  const cpuPct = p.cpu[1] ? (p.cpu[0] / p.cpu[1]) * 100 : 0;
  const memPct = p.memory[1] ? (p.memory[0] / p.memory[1]) * 100 : 0;
  return (
    <Panel
      title={p.name}
      actions={
        p.id && (
          <>
            {!p.provider && (
              <Button variant="ghost" onClick={() => cmd.mutate()}>
                <Plus className="size-3.5" /> Add node
              </Button>
            )}
            <Link to={`/compute/node-pools/${p.name}` as string}>
              <IconButton label="Edit">
                <Pencil className="size-3.5" />
              </IconButton>
            </Link>
            <IconButton label="Delete" onClick={async () => (await confirmAction(`Delete pool ${p.name}? It must be empty.`)) && del.mutate()}>
              <Trash2 className="size-3.5" />
            </IconButton>
          </>
        )
      }
    >
      <div className="flex flex-col gap-2 text-xs">
        <div className="flex flex-wrap items-center gap-x-6 gap-y-1">
          {p.role === "edge" && <StatusBadge tone="info">edge</StatusBadge>}
          <span className="text-muted">
            {p.id
              ? p.provider
                ? `${p.provider} · ${p.min}–${p.max} nodes${p.spec.autoscale ? ", autoscaled" : ""}`
                : "manual · nodes join by hand"
              : "nodes outside any pool"}
          </span>
          {p.provider && (
            <span className="text-faint font-mono">
              {p.spec.region} · {p.spec.type} · {p.spec.image}
            </span>
          )}
          <span className="flex items-center gap-1.5">
            CPU <Meter value={cpuPct} label={`${p.cpu[0].toFixed(2)}/${p.cpu[1].toFixed(1)}`} className="w-48" />
          </span>
          <span className="flex items-center gap-1.5">
            Memory <Meter value={memPct} label={`${(p.memory[0] / 1024).toFixed(1)}/${(p.memory[1] / 1024).toFixed(1)} GiB`} className="w-56" />
          </span>
        </div>
        {join && <CopyBox wrap value={join} />}
        <DataTable
          rows={p.nodes ?? []}
          rowKey={(n) => n.id}
          empty={<span className="text-faint block py-2 pl-1">No nodes.</span>}
          columns={[
            { header: "Node", cell: (n) => <span className="font-medium">{n.name}</span> },
            {
              header: "State",
              cell: (n) => (
                <div className="flex gap-1">
                  <StatusBadge tone={n.status === "ready" ? "ok" : n.status === "suspect" ? "warn" : "bad"}>{n.status}</StatusBadge>
                  {n.draining && <StatusBadge tone="warn">draining</StatusBadge>}
                </div>
              ),
            },
            { header: "Reserved", cell: (n) => <Meter value={n.reservedPercent} className="w-40" /> },
            { header: "Tasks", cell: (n) => <span className="text-muted">{n.tasks}</span> },
            { header: "Address", className: "w-full", cell: (n) => <span className="text-muted font-mono">{n.address || "—"}</span> },
            {
              header: "Scale-in",
              cell: (n) =>
                p.id ? (
                  <span className="whitespace-nowrap">
                    <Toggle checked={n.scaleInProtected} onChange={() => protect.mutate(n)} label="protected" />
                  </span>
                ) : null,
            },
          ]}
        />
        {(p.servers ?? []).length > 0 && (
          <div className="flex flex-col gap-0.5">
            {(p.servers ?? []).map((s) => (
              <span key={s.serverId} className={s.state === "failed" ? "text-bad" : "text-muted"}>
                server {s.name}: {s.state}
                {s.message ? ` (${s.message})` : ""}
              </span>
            ))}
          </div>
        )}
        {events.items.length > 0 && (
          <details>
            <summary className="text-muted cursor-pointer">Scaling history</summary>
            <div className="mt-1 flex flex-col gap-0.5">
              {events.items.map((e) => (
                <span key={e.id} className="break-words">
                  <span className="text-faint">{new Date(e.at).toLocaleString()}</span>{" "}
                  <StatusBadge tone={e.kind === "failed" ? "bad" : e.kind === "info" ? "neutral" : "info"}>{e.kind}</StatusBadge> {e.message}
                </span>
              ))}
              <LoadMore more={events.hasMore} loading={events.isFetchingNextPage} onMore={events.loadMore} label="Older events" />
            </div>
          </details>
        )}
        {(cmd.error || del.error || protect.error) && <Alert>{errText(cmd.error ?? del.error ?? protect.error, "Failed")}</Alert>}
      </div>
    </Panel>
  );
}

/** Accounts that need more than one token. They only move floating IPs. */
const accountFields: Record<string, { key: string; label: string; secret?: boolean; placeholder?: string }[]> = {
  aws: [
    { key: "accessKeyId", label: "Access key ID", placeholder: "AKIA…" },
    { key: "secretKey", label: "Secret access key", secret: true },
    { key: "region", label: "Region", placeholder: "eu-central-1" },
  ],
  contabo: [
    { key: "clientId", label: "Client ID" },
    { key: "clientSecret", label: "Client secret", secret: true },
    { key: "username", label: "API user" },
    { key: "password", label: "API password", secret: true },
  ],
};

function ProvidersPanel() {
  const qc = useQueryClient();
  const { data: providers = [] } = useProviders();
  const [name, setName] = useState("");
  const [type, setType] = useState("hetzner");
  const [token, setToken] = useState("");
  const [url, setUrl] = useState("");
  const [extra, setExtra] = useState<Record<string, string>>({});
  const fields = accountFields[type];
  const add = useMutation({
    mutationFn: () => api("POST", "/cloud-providers", { name, type, config: fields ? extra : { token, url } }),
    onSuccess: () => {
      setName("");
      setToken("");
      setUrl("");
      setExtra({});
      void qc.invalidateQueries({ queryKey: ["cloud-providers"] });
    },
  });
  const del = useMutation({ mutationFn: (id: string) => api("DELETE", `/cloud-providers/${id}`), onSuccess: () => qc.invalidateQueries({ queryKey: ["cloud-providers"] }) });
  return (
    <Panel title="Cloud providers">
      <div className="flex flex-col gap-3 text-xs">
        {providers.length === 0 && <span className="text-faint">No provider yet: pools join nodes by hand.</span>}
        {providers.length > 0 && (
          <div className="divide-line border-line divide-y border-b">
            {providers.map((p) => (
              <div key={p.id} className="flex min-w-0 items-center gap-2 py-1">
                <Cloud className="text-muted size-3.5 shrink-0" />
                <span className="font-medium">{p.name}</span>
                <span className="text-muted">{p.type}</span>
                <span className="text-faint min-w-0 flex-1 truncate font-mono">{p.summary}</span>
                <IconButton label="Delete" onClick={async () => (await confirmAction(`Delete provider ${p.name}?`)) && del.mutate(p.id)}>
                  <Trash2 className="size-3.5" />
                </IconButton>
              </div>
            ))}
          </div>
        )}
        <div className="flex flex-wrap items-end gap-2">
          <Field label="Name">
            <Input value={name} onChange={(e) => setName(e.target.value)} placeholder="hcloud" className="h-7 w-36" />
          </Field>
          <Field label="Type">
            <Select
              value={type}
              onChange={(v) => {
                setType(v);
                setExtra({});
              }}
              size="sm"
              className="w-full w-44"
            >
              <option value="hetzner">Hetzner Cloud</option>
              <option value="digitalocean">DigitalOcean</option>
              <option value="webhook">Webhook</option>
              <option value="aws">AWS (floating IPs)</option>
              <option value="contabo">Contabo (floating IPs)</option>
            </Select>
          </Field>
          {fields ? (
            fields.map((f) => (
              <Field key={f.key} label={f.label}>
                <Input
                  type={f.secret ? "password" : "text"}
                  value={extra[f.key] ?? ""}
                  onChange={(e) => setExtra({ ...extra, [f.key]: e.target.value })}
                  placeholder={f.placeholder}
                  className="h-7 w-56"
                  autoComplete="off"
                />
              </Field>
            ))
          ) : type === "webhook" ? (
            <Field label="URL">
              <Input value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://provision.example.com/hook" className="h-7 w-80" />
            </Field>
          ) : (
            <Field label="API token">
              <Input type="password" value={token} onChange={(e) => setToken(e.target.value)} className="h-7 w-80" autoComplete="off" />
            </Field>
          )}
          <Button disabled={!name || add.isPending} onClick={() => add.mutate()}>
            <Plus className="size-3.5" /> Add
          </Button>
        </div>
        {type === "contabo" && <span className="text-warn">Contabo support follows its published API and has not been tried with a real account yet.</span>}
        <span className="text-faint">
          Tokens are sealed with the master key and never shown again. Servers carry the label syncloud-pool. AWS and Contabo accounts only move floating IPs.
        </span>
        {(add.error || del.error) && <Alert>{errText(add.error ?? del.error, "Failed")}</Alert>}
      </div>
    </Panel>
  );
}

/** Create or edit a node pool, as a full page. */
export function NodePoolPage() {
  const { name: ref } = useParams({ strict: false }) as { name?: string };
  const isNew = !ref;
  const navigate = useNavigate();
  const qc = useQueryClient();
  const { data: pools } = usePools();
  const { data: providers = [] } = useProviders();
  const existing = pools?.find((p) => p.name === ref);
  const regions = useRegions();
  const zones = useZones();
  // What other pools use, as each provider has its own names.
  const used = (key: "region" | "type" | "image") => (pools ?? []).flatMap((p) => (p.provider === provider && p.spec[key] ? [p.spec[key]] : []));
  const [name, setName] = useState("");
  const [role, setRole] = useState<"worker" | "edge">("worker");
  const [provider, setProvider] = useState("");
  const [min, setMin] = useState(0);
  const [max, setMax] = useState(3);
  const [spec, setSpec] = useState<PoolSpec>({ autoscale: true, nodeCpu: 2, nodeMemoryMiB: 4096 });
  const [loaded, setLoaded] = useState(false);
  useEffect(() => {
    if (existing && !loaded) {
      setName(existing.name);
      setRole(existing.role);
      setProvider(existing.provider);
      setMin(existing.min);
      setMax(existing.max);
      setSpec(existing.spec);
      setLoaded(true);
    }
  }, [existing, loaded]);
  const patch = (p: Partial<PoolSpec>) => setSpec({ ...spec, ...p });
  const back = () => navigate({ to: "/compute/node-pools" as string });
  const save = useMutation({
    mutationFn: () => {
      const body = { name, role, provider, min, max, spec: provider ? spec : { autoscale: false, regionLabel: spec.regionLabel, zoneLabel: spec.zoneLabel } };
      return isNew ? api("POST", "/node-pools", body) : api("PUT", `/node-pools/${ref}`, body);
    },
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["node-pools"] });
      void back();
    },
  });
  const num = (v: string) => (v === "" ? undefined : Number(v));
  return (
    <form
      onSubmit={(e) => {
        e.preventDefault();
        save.mutate();
      }}
      className={cn("flex flex-col", stack)}
    >
      <PageHeader
        crumbs={["Compute", "Node pools"]}
        title={isNew ? "New node pool" : `Pool ${ref}`}
        actions={
          <>
            <Button variant="ghost" onClick={back}>
              Cancel
            </Button>
            <Button type="submit" variant="primary" disabled={!name || save.isPending}>
              {isNew ? "Create pool" : "Save"}
            </Button>
          </>
        }
      />
      <FormSections className="max-w-5xl">
        <FormSection title="Pool">
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
            <Field label="Name">
              <Input value={name} onChange={(e) => setName(e.target.value)} disabled={!isNew} placeholder="workers" autoFocus={isNew} />
            </Field>
            <ChoiceField label="Role" hint={role === "edge" ? "Runs a Traefik replica; takes no tasks" : "Runs tasks"}>
              <Segmented
                label="Role"
                value={role}
                onChange={setRole}
                options={[
                  { value: "worker", label: "Worker", icon: Cpu },
                  { value: "edge", label: "Edge", icon: Globe },
                ]}
              />
            </ChoiceField>
            <Field label="Servers" hint={provider ? "created through the provider" : "nodes join with a command"}>
              <Select value={provider} onChange={setProvider} className="w-full">
                <option value="">manual (join by hand)</option>
                {providers
                  .filter((p) => !accountFields[p.type])
                  .map((p) => (
                  <option key={p.id} value={p.name}>
                    {p.name} ({p.type})
                  </option>
                ))}
              </Select>
            </Field>
          </div>
        </FormSection>
        <FormSection
          title="Place"
          description="Where this pool's servers are, for spreading services and using the nearest copy. A label set on a node wins."
        >
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
            <Field label="Region label">
              <Combobox value={spec.regionLabel ?? ""} onChange={(v) => patch({ regionLabel: v })} suggestions={[...regions, ...REGION_LABELS]} placeholder="eu-central" />
            </Field>
            <Field label="Zone label">
              <Combobox value={spec.zoneLabel ?? ""} onChange={(v) => patch({ zoneLabel: v })} suggestions={[...zones, ...ZONE_LABELS]} placeholder="contabo-nbg" />
            </Field>
          </div>
        </FormSection>
        {provider && (
          <>
            <FormSection title="Servers">
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                <Field label="Region">
                  <Combobox value={spec.region ?? ""} onChange={(v) => patch({ region: v })} suggestions={used("region")} placeholder="fsn1, fra1" />
                </Field>
                <Field label="Type">
                  <Combobox value={spec.type ?? ""} onChange={(v) => patch({ type: v })} suggestions={used("type")} placeholder="cx32, s-2vcpu-4gb" />
                </Field>
                <Field label="Image">
                  <Combobox value={spec.image ?? ""} onChange={(v) => patch({ image: v })} suggestions={used("image")} placeholder="ubuntu-24.04" />
                </Field>
                <Field label="CPU cores per server" hint="for planning">
                  <Input type="number" min={1} presets={[1, 2, 4, 8, 16]} value={spec.nodeCpu ?? ""} onChange={(e) => patch({ nodeCpu: num(e.target.value) })} />
                </Field>
                <Field label="Memory per server (MiB)">
                  <Input type="number" min={256} presets={[1, 2, 4, 8, 16].map((g) => ({ value: g * 1024, label: `${g} GB` }))} value={spec.nodeMemoryMiB ?? ""} onChange={(e) => patch({ nodeMemoryMiB: num(e.target.value) })} />
                </Field>
                <Field label="SSH keys" hint="provider key names or IDs, comma-separated">
                  <Input
                    value={(spec.sshKeys ?? []).join(", ")}
                    onChange={(e) => patch({ sshKeys: e.target.value.split(",").map((s) => s.trim()).filter(Boolean) })}
                  />
                </Field>
              </div>
            </FormSection>
            <FormSection
              title="Size and autoscaling"
              description="New servers run cloud-init that joins the cluster with a single-use token. A node is removed only when its tasks fit on the pool's other nodes; it is drained first, and protected nodes are never removed."
            >
              <div className="grid grid-cols-2 gap-3 sm:grid-cols-3">
                <Field label="Minimum nodes">
                  <Input type="number" min={0} presets={[0, 1, 2, 3]} value={min} onChange={(e) => setMin(Number(e.target.value))} />
                </Field>
                <Field label="Maximum nodes">
                  <Input type="number" min={0} presets={[3, 5, 10, 20]} value={max} onChange={(e) => setMax(Number(e.target.value))} />
                </Field>
              </div>
              <Toggle checked={!!spec.autoscale} onChange={(v) => patch({ autoscale: v })} label="Add and remove servers automatically" />
              {spec.autoscale && (
                <div className="grid grid-cols-2 gap-3 sm:grid-cols-3">
                  <Field label="Add when tasks wait (s)" hint="no node can take them">
                    <Input type="number" unit="s" presets={[30, 60, 300]} value={spec.pendingAfter ?? 60} onChange={(e) => patch({ pendingAfter: num(e.target.value) })} />
                  </Field>
                  <Field label="Add above (% reserved)">
                    <Input type="number" unit="%" presets={[70, 80, 90]} value={spec.headroom ?? 80} onChange={(e) => patch({ headroom: num(e.target.value) })} />
                  </Field>
                  <Field label="Remove below (% reserved)">
                    <Input type="number" unit="%" presets={[20, 40, 60]} value={spec.scaleInBelow ?? 40} onChange={(e) => patch({ scaleInBelow: num(e.target.value) })} />
                  </Field>
                  <Field label="…for (s)">
                    <Input type="number" unit="s" presets={[{ value: 60, label: "1 min" }, { value: 300, label: "5 min" }, { value: 600, label: "10 min" }, { value: 1800, label: "30 min" }]} value={spec.scaleInAfter ?? 600} onChange={(e) => patch({ scaleInAfter: num(e.target.value) })} />
                  </Field>
                  <Field label="Nodes per step">
                    <Input type="number" presets={[1, 2, 4]} value={spec.maxStep ?? 2} onChange={(e) => patch({ maxStep: num(e.target.value) })} />
                  </Field>
                  <Field label="Join timeout (s)" hint="a server that does not join is deleted">
                    <Input type="number" unit="s" presets={[{ value: 60, label: "1 min" }, { value: 300, label: "5 min" }, { value: 600, label: "10 min" }, { value: 1800, label: "30 min" }]} value={spec.joinTimeout ?? 600} onChange={(e) => patch({ joinTimeout: num(e.target.value) })} />
                  </Field>
                </div>
              )}
            </FormSection>
          </>
        )}
      </FormSections>
      {save.error && <Alert>{errText(save.error, "Could not save the pool")}</Alert>}
    </form>
  );
}

/** Traefik replicas on edge pools and projects' load-balancer nodes. */
export function EdgeNodesPage() {
  const { data, isLoading } = useQuery({
    queryKey: ["edges"],
    queryFn: async () =>
      (
        await api<{
          items: {
            nodeId: string;
            node: string;
            meshIp: string;
            address: string;
            state: string;
            error?: string;
            container: string;
            checkedAt: string;
            edgePool: boolean;
            projects: string[];
          }[];
        }>("GET", "/edges")
      ).items,
    refetchInterval: 5000,
  });
  const edges = data ?? [];
  return (
    <div className={cn("flex flex-col", stack)}>
      <PageHeader crumbs={["Network"]} title="Load balancers" />
      <Alert tone="info">
        The controller serves every project's public traffic unless the project chose its own nodes (Project › Settings › Load balancer). Those nodes, and
        nodes in an <span className="font-mono">edge</span> pool, run a Traefik replica fed by the controller over the private network, and keep serving with
        the last configuration when the controller is down. Edge pools serve the same routes as the controller; a project's own nodes serve only that
        project.
      </Alert>
      <Panel>
        <DataTable
          rows={edges}
          rowKey={(e) => e.nodeId}
          empty={
            !isLoading && (
              <EmptyState icon={Globe} title="Only the controller">
                Choose nodes for a project under its Settings › Load balancer, or create a pool with the edge role (Compute › Node pools).
              </EmptyState>
            )
          }
          columns={[
            { header: "Node", cell: (e) => <NodeLink id={e.nodeId} name={e.node} className="font-medium" /> },
            { header: "Health", cell: (e) => <StatusBadge tone={e.state === "healthy" ? "ok" : e.state === "starting" ? "info" : "bad"}>{e.state}</StatusBadge> },
            {
              header: "Serves",
              cell: (e) => (
                <span className="flex flex-wrap items-center gap-1">
                  {e.edgePool && <StatusBadge tone="info">edge pool: like the controller</StatusBadge>}
                  {(e.projects ?? []).map((p) => (
                    <Link key={p} to={`/projects/${p}` as string} className="hover:text-accent font-mono">
                      {p}
                    </Link>
                  ))}
                </span>
              ),
            },
            { header: "Public address", cell: (e) => <span className="font-mono">{e.address || "—"}</span> },
            { header: "Mesh address", cell: (e) => <span className="text-muted font-mono">{e.meshIp}</span> },
            { header: "Replica", cell: (e) => <span className="text-muted">{e.container || "—"}</span> },
            { header: "", className: "w-full", cell: (e) => <span className="text-bad">{e.error}</span> },
          ]}
        />
      </Panel>
    </div>
  );
}
