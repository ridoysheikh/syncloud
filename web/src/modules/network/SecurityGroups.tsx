import { useEffect, useMemo, useState, type FormEvent } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { ArrowDownToLine, ArrowUpFromLine, Ban, Gauge, Pencil, Plus, Route as RouteIcon, Server, ShieldCheck, ShieldX, Trash2, X } from "lucide-react";
import { api, ApiError } from "@/lib/api";
import { useNodes } from "@/lib/nodes";
import { useProjects, useServices } from "@/lib/workloads";
import { PageHeader } from "@/ui/PageHeader";
import { Panel } from "@/ui/Panel";
import { DataTable } from "@/ui/DataTable";
import { EmptyState } from "@/ui/EmptyState";
import { Alert, Button, Field, IconButton, Input, StatusBadge } from "@/ui/controls";
import { ChipSelect, ChoiceField, Segmented } from "@/ui/choice";
import { cn, stack } from "@/ui/cn";
import { confirmAction } from "@/ui/dialogs";
import { Select } from "@/ui/select";
import { PickList, PickOne, type PickOption } from "@/ui/PickList";
import { portOptions, validatePorts } from "./addresses";
import { useBlocker } from "./HostFirewall";

export interface SGRule {
  protocol: "tcp" | "udp" | "icmp" | "any";
  ports: string;
  peers: string[];
  description: string;
  packets?: number;
  bytes?: number;
}

export interface SecurityGroup {
  id: string;
  project: string;
  name: string;
  description: string;
  default: boolean;
  inbound: SGRule[];
  outbound: SGRule[];
  services: string[];
  members: string[];
  updatedAt: string;
}


export function useSecurityGroups() {
  return useQuery({
    queryKey: ["security-groups"],
    queryFn: () => api<{ items: SecurityGroup[]; nodeErrors: Record<string, string> }>("GET", "/security-groups"),
    refetchInterval: 15_000,
  });
}

export function ruleWhat(r: SGRule) {
  if (r.protocol === "any") return "all traffic";
  return `${r.protocol}${r.ports ? ` ${r.ports}` : ""}`;
}

/** A peer as words: "service shop/production/web", "anywhere". */
export function peerLabel(p: string) {
  if (p === "any") return "anywhere";
  if (p === "cluster") return "cluster nodes";
  if (p === "environment:self") return "same environment";
  if (p === "project:self") return "same project";
  const [kind, rest] = p.split(/:(.*)/s);
  return rest ? `${kind} ${rest}` : p;
}

function hits(n?: number) {
  if (!n) return <span className="text-faint">0</span>;
  return n >= 1e6 ? `${(n / 1e6).toFixed(1)}M` : n >= 1e3 ? `${(n / 1e3).toFixed(1)}k` : String(n);
}

function RuleList({ rules, dir }: { rules: SGRule[]; dir: "in" | "out" }) {
  if (rules.length === 0) return <span className="text-faint">{dir === "in" ? "nothing allowed in" : "nothing allowed out"}</span>;
  return (
    <div className="flex flex-col gap-0.5">
      {rules.map((r, i) => (
        <span key={i}>
          <span className="font-mono">{ruleWhat(r)}</span>
          <span className="text-muted">
            {" "}
            {dir === "in" ? "from" : "to"} {r.peers.map(peerLabel).join(", ")}
          </span>
          {r.description && <span className="text-faint"> · {r.description}</span>}
          <span className="text-faint ml-1.5 text-[10px]" title="packets matched since the agents started">
            {hits(r.packets)} {r.packets === 1 ? "hit" : "hits"}
          </span>
        </span>
      ))}
    </div>
  );
}

/** Network › Security groups: every project's groups (§8.3). */
export function SecurityGroupsPage() {
  const { data, isLoading } = useSecurityGroups();
  const qc = useQueryClient();
  const del = useMutation({
    mutationFn: (g: SecurityGroup) => api("DELETE", `/projects/${g.project}/security-groups/${g.name}`),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["security-groups"] }),
  });
  const groups = data?.items ?? [];
  const nodeErrors = Object.entries(data?.nodeErrors ?? {});
  return (
    <div className={cn("flex flex-col", stack)}>
      <PageHeader
        crumbs={["Network"]}
        title="Security groups"
        actions={
          <Link to={"/network/security-groups/new" as string}>
            <Button variant="primary">
              <Plus className="size-3.5" /> New group
            </Button>
          </Link>
        }
      />
      <Alert tone="info">
        Groups only allow traffic; everything else between containers is dropped. A service uses the groups attached to it, or its project's{" "}
        <span className="font-mono">default</span> group (services in the same environment reach each other, all outbound traffic is allowed).
        Cluster nodes (Traefik, health checks) always reach every task.
      </Alert>
      {nodeErrors.map(([n, e]) => (
        <Alert key={n} tone="warn">
          Node {n} does not enforce security groups: {e}
        </Alert>
      ))}
      {del.error && <Alert>{del.error instanceof ApiError ? del.error.message : "Could not delete"}</Alert>}
      <Panel title="Groups">
        <DataTable
          rows={groups}
          rowKey={(g) => g.id}
          empty={!isLoading && <EmptyState icon={ShieldCheck} title="No projects yet" />}
          columns={[
            {
              header: "Group",
              cell: (g) => (
                <div className="flex flex-col py-1">
                  <Link to={`/network/security-groups/${g.project}/${g.name}` as string} className="hover:text-accent font-medium">
                    {g.project}/{g.name}
                  </Link>
                  {g.default && <span className="text-faint">default</span>}
                </div>
              ),
            },
            { header: "Inbound", className: "w-1/3", cell: (g) => <RuleList rules={g.inbound} dir="in" /> },
            { header: "Outbound", className: "w-1/4", cell: (g) => <RuleList rules={g.outbound} dir="out" /> },
            {
              header: "Members",
              cell: (g) =>
                g.members.length ? (
                  <div className="flex flex-col">
                    {g.members.map((m) => (
                      <Link key={m} to={`/projects/${g.project}/${m.split("/")[0]}/services/${m.split("/")[1]}` as string} className="hover:text-accent">
                        {m}
                      </Link>
                    ))}
                  </div>
                ) : (
                  <span className="text-faint">none</span>
                ),
            },
            {
              header: "",
              cell: (g) => (
                <div className="flex">
                  <Link to={`/network/security-groups/${g.project}/${g.name}` as string}>
                    <IconButton label="Edit">
                      <Pencil className="size-3.5" />
                    </IconButton>
                  </Link>
                  {!g.default && (
                    <IconButton
                      label="Delete"
                      onClick={async () => (await confirmAction(`Delete ${g.project}/${g.name}? Its services fall back to the default group unless they have another.`)) && del.mutate(g)}
                    >
                      <Trash2 className="size-3.5" />
                    </IconButton>
                  )}
                </div>
              ),
            },
          ]}
        />
      </Panel>
      <ReachabilityPanel />
    </div>
  );
}

interface Verdict {
  from: string;
  to: string;
  protocol: string;
  port: number;
  verdict: {
    allowed: boolean;
    reason: string;
    egress?: { group: string; direction: string; index: number; rule: SGRule };
    ingress?: { group: string; direction: string; index: number; rule: SGRule };
  };
}

/** "Can A reach B?" (§8.3), answered with the deciding rule. */
export function ReachabilityPanel({ to: fixedTo }: { to?: string }) {
  const { data: services = [] } = useServices();
  const paths = useMemo(() => services.map((s) => `${s.project}/${s.environment}/${s.name}`).sort(), [services]);
  const pathOptions = useMemo<PickOption[]>(
    () => [
      { value: "platform", label: "platform", hint: "SynCloud itself", group: "Platform" },
      ...paths.map((p) => ({ value: p, group: "Services" })),
    ],
    [paths],
  );
  const [from, setFrom] = useState("");
  const [to, setTo] = useState(fixedTo ?? "");
  const [protocol, setProtocol] = useState("tcp");
  const [port, setPort] = useState("");
  const check = useMutation({
    mutationFn: () => api<Verdict>("POST", "/network/reachability", { from, to, protocol, port: Number(port) || 0 }),
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    check.mutate();
  };
  const v = check.data;
  return (
    <Panel title="Reachability check">
      <form onSubmit={submit} className="flex flex-wrap items-end gap-2">
        <Field label="From (a service, an IP address or platform)">
          <PickOne
            label="From"
            value={from}
            onChange={setFrom}
            options={pathOptions}
            validate={validateEndpoint}
            customLabel="An IP address"
            customPlaceholder="203.0.113.7"
            searchPlaceholder="Search services…"
            placeholder="Choose a service"
            className="w-64"
          />
        </Field>
        {!fixedTo && (
          <Field label="To">
            <PickOne
              label="To"
              value={to}
              onChange={setTo}
              options={pathOptions}
              validate={validateEndpoint}
              customLabel="An IP address"
              customPlaceholder="203.0.113.7"
              searchPlaceholder="Search services…"
              placeholder="Choose a service"
              className="w-64"
            />
          </Field>
        )}
        <Field label="Protocol">
          <Select value={protocol} onChange={setProtocol}>
            <option value="tcp">TCP</option>
            <option value="udp">UDP</option>
            <option value="icmp">ICMP</option>
          </Select>
        </Field>
        <Field label="Port">
          <PickOne
            label="Port"
            value={port}
            onChange={setPort}
            options={portOptions}
            validate={(v) => (/^\d{1,5}$/.test(v) ? validatePorts(v) : "Use a single port")}
            customLabel="Port"
            customPlaceholder="5432"
            searchPlaceholder="Search ports or services…"
            placeholder="Choose a port"
            disabled={protocol === "icmp"}
            className="w-44"
          />
        </Field>
        <Button type="submit" variant="primary" disabled={!from || !to || check.isPending}>
          <RouteIcon className="size-3.5" /> Check
        </Button>
      </form>
      {check.error && (
        <div className="mt-2">
          <Alert>{check.error instanceof ApiError ? check.error.message : "Check failed"}</Alert>
        </div>
      )}
      {v && (
        <div className={cn("mt-3 flex items-start gap-2 border-l-2 pl-2.5 text-xs", v.verdict.allowed ? "border-ok" : "border-bad")}>
          {v.verdict.allowed ? <ShieldCheck className="text-ok mt-0.5 size-4 shrink-0" /> : <ShieldX className="text-bad mt-0.5 size-4 shrink-0" />}
          <div className="flex flex-col gap-0.5">
            <span>
              <span className={cn("font-medium", v.verdict.allowed ? "text-ok" : "text-bad")}>{v.verdict.allowed ? "Allowed" : "Blocked"}</span>{" "}
              <span className="font-mono">
                {v.from} → {v.to} {v.protocol}
                {v.protocol !== "icmp" && `/${v.port}`}
              </span>
            </span>
            <span className="text-muted">{v.verdict.reason}</span>
            {[v.verdict.egress, v.verdict.ingress].map(
              (m) =>
                m && (
                  <span key={m.direction} className="text-muted">
                    {m.direction === "in" ? "Inbound" : "Outbound"} rule {m.index + 1} of{" "}
                    <Link to={`/network/security-groups/${m.group}` as string} className="hover:text-accent font-mono">
                      {m.group}
                    </Link>
                    : <span className="font-mono">{ruleWhat(m.rule)}</span> {m.direction === "in" ? "from" : "to"} {m.rule.peers.map(peerLabel).join(", ")}
                  </span>
                ),
            )}
          </div>
        </div>
      )}
    </Panel>
  );
}

const emptyRule = (): SGRule => ({ protocol: "tcp", ports: "", peers: [], description: "" });

const peerGroups: [RegExp, string][] = [
  [/^(any|cluster|environment:self|project:self)$/, "Built in"],
  [/^environment:/, "Environments"],
  [/^service:/, "Services"],
  [/^group:/, "Security groups"],
  [/^project:/, "Projects"],
];

/** The peers a rule may name, grouped by kind. */
function peerOptions(suggestions: string[]): PickOption[] {
  const out: PickOption[] = [];
  for (const [re, group] of peerGroups)
    for (const v of suggestions)
      if (re.test(v)) out.push({ value: v, label: v, hint: peerLabel(v) === v ? undefined : peerLabel(v), group });
  return out;
}

/** A custom peer: a CIDR/IP, or any reference the server checks (kind:name). */
const validatePeer = (v: string) => (/\s|,/.test(v) ? "A peer has no spaces or commas" : null);

const validateEndpoint = (v: string) =>
  /^[0-9a-fA-F:.]+$/.test(v) && (v.includes(".") || v.includes(":")) ? null : "Use an IP address, or pick a service";

function RulesEditor({ title, dir, rules, onChange, suggestions }: { title: string; dir: "in" | "out"; rules: SGRule[]; onChange: (r: SGRule[]) => void; suggestions: string[] }) {
  const set = (i: number, patch: Partial<SGRule>) => onChange(rules.map((r, j) => (i === j ? { ...r, ...patch } : r)));
  const options = useMemo(() => peerOptions(suggestions), [suggestions]);
  return (
    <Panel title={title}>
      <div className="flex flex-col gap-1.5">
        {rules.length === 0 && (
          <span className="text-faint text-xs">{dir === "in" ? "Nothing may connect to the members." : "The members may not open any connection."}</span>
        )}
        {rules.map((r, i) => (
          <div
            key={i}
            className="border-line grid grid-cols-1 items-start gap-1.5 border-b pb-3 md:grid-cols-[5.5rem_11rem_minmax(0,2fr)_minmax(0,1fr)_auto] md:border-b-0 md:pb-0"
          >
            <Select value={r.protocol} onChange={(v) => set(i, { protocol: v as SGRule["protocol"], ports: "" })} size="sm">
              <option value="tcp">TCP</option>
              <option value="udp">UDP</option>
              <option value="icmp">ICMP</option>
              <option value="any">All</option>
            </Select>
            <PickOne
              label="Port"
              size="sm"
              value={r.ports}
              disabled={r.protocol === "icmp" || r.protocol === "any"}
              onChange={(ports) => set(i, { ports })}
              options={portOptions}
              validate={validatePorts}
              customLabel="Port or range"
              customPlaceholder="8000-8100"
              searchPlaceholder="Search ports or services…"
              placeholder="All ports"
              none={r.protocol === "tcp" || r.protocol === "udp" ? { label: "All ports", value: "" } : undefined}
            />
            <PickList
              label="Peers"
              value={r.peers}
              onChange={(peers) => set(i, { peers })}
              options={options}
              validate={validatePeer}
              customLabel="CIDR, IP or reference"
              customPlaceholder="203.0.113.0/24"
              searchPlaceholder="Search peers…"
              empty="no peer"
              addLabel="Add peer"
            />
            <Input value={r.description} onChange={(e) => set(i, { description: e.target.value })} placeholder="description" className="h-7" />
            <IconButton label="Remove rule" onClick={() => onChange(rules.filter((_, j) => j !== i))}>
              <X className="size-3.5" />
            </IconButton>
          </div>
        ))}
        <div>
          <Button variant="ghost" onClick={() => onChange([...rules, emptyRule()])}>
            <Plus className="size-3.5" /> Add {dir === "in" ? "inbound" : "outbound"} rule
          </Button>
        </div>
      </div>
    </Panel>
  );
}

interface Change {
  service: string;
  lines: string[];
  tasks: number;
  nodes: string[];
}

/** Create or edit a security group, with a live preview of what changes. */
export function SecurityGroupPage() {
  const params = useParams({ strict: false }) as { project?: string; group?: string };
  const isNew = !params.group;
  const navigate = useNavigate();
  const qc = useQueryClient();
  const { data: projects = [] } = useProjects();
  const { data: services = [] } = useServices();
  const { data: all } = useSecurityGroups();
  const existing = all?.items.find((g) => g.project === params.project && g.name === params.group);
  const [project, setProject] = useState(params.project ?? new URLSearchParams(window.location.search).get("project") ?? "");
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [inbound, setInbound] = useState<SGRule[]>([emptyRule()]);
  const [outbound, setOutbound] = useState<SGRule[]>([{ protocol: "any", ports: "", peers: ["any"], description: "All outbound traffic" }]);
  const [attached, setAttached] = useState<string[]>([]);
  const [loaded, setLoaded] = useState(false);
  useEffect(() => {
    if (existing && !loaded) {
      setProject(existing.project);
      setName(existing.name);
      setDescription(existing.description);
      setInbound(existing.inbound.map(({ packets: _p, bytes: _b, ...r }) => r));
      setOutbound(existing.outbound.map(({ packets: _p, bytes: _b, ...r }) => r));
      setAttached(existing.services);
      setLoaded(true);
    }
  }, [existing, loaded]);
  useEffect(() => {
    if (isNew && !project && projects[0]) setProject(projects[0].name);
  }, [isNew, project, projects]);

  const projectServices = services.filter((s) => s.project === project).map((s) => `${s.environment}/${s.name}`).sort();
  const suggestions = useMemo(() => {
    const envs = projects.find((p) => p.name === project)?.environments ?? [];
    return [
      "environment:self",
      "project:self",
      "any",
      "cluster",
      ...envs.map((e) => `environment:${e}`),
      ...projectServices.map((s) => `service:${s}`),
      ...(all?.items ?? []).filter((g) => g.project === project).map((g) => `group:${g.name}`),
      ...services.filter((s) => s.project !== project).map((s) => `service:${s.project}/${s.environment}/${s.name}`),
      ...projects.filter((p) => p.name !== project).map((p) => `project:${p.name}`),
    ];
  }, [projects, project, services, all, projectServices]);

  const body = { name, description, inbound, outbound, services: attached };
  // Preview what saving would change, a moment after each edit.
  const [preview, setPreview] = useState<{ changes: Change[] } | null>(null);
  const [previewError, setPreviewError] = useState("");
  const bodyKey = JSON.stringify(body);
  useEffect(() => {
    if (!project || !name || (!isNew && !loaded)) return;
    const t = setTimeout(() => {
      api<{ changes: Change[] }>("POST", `/projects/${project}/security-groups/preview`, { ...body, existing: params.group ?? "" })
        .then((p) => {
          setPreview(p);
          setPreviewError("");
        })
        .catch((e) => setPreviewError(e instanceof ApiError ? e.message : "Preview failed"));
    }, 400);
    return () => clearTimeout(t);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [bodyKey, project, loaded]);

  const save = useMutation({
    mutationFn: () =>
      isNew ? api("POST", `/projects/${project}/security-groups`, body) : api("PUT", `/projects/${project}/security-groups/${params.group}`, body),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["security-groups"] });
      void navigate({ to: "/network/security-groups" as string });
    },
  });

  if (!isNew && all && !existing) {
    return (
      <div className={cn("flex flex-col", stack)}>
        <PageHeader crumbs={["Network", "Security groups"]} title="Group not found" />
      </div>
    );
  }
  return (
    <form
      onSubmit={(e) => {
        e.preventDefault();
        save.mutate();
      }}
      className={cn("flex flex-col", stack)}
    >
      <PageHeader
        crumbs={["Network", "Security groups"]}
        title={isNew ? "New security group" : `${project}/${name}`}
        actions={
          <>
            <Button variant="ghost" onClick={() => navigate({ to: "/network/security-groups" as string })}>
              Cancel
            </Button>
            <Button type="submit" variant="primary" disabled={!project || !name || save.isPending}>
              <ShieldCheck className="size-3.5" /> {isNew ? "Create group" : "Save and apply"}
            </Button>
          </>
        }
      />
      <Panel title="Group">
        <div className="grid max-w-4xl grid-cols-1 gap-2 sm:grid-cols-3">
          <Field label="Project">
            <Select value={project} onChange={setProject} disabled={!isNew} className="w-full">
              {projects.map((p) => (
                <option key={p.name}>{p.name}</option>
              ))}
            </Select>
          </Field>
          <Field label="Name">
            <Input value={name} onChange={(e) => setName(e.target.value)} disabled={existing?.default} placeholder="db" className="font-mono" autoFocus={isNew} />
          </Field>
          <Field label="Description">
            <Input value={description} onChange={(e) => setDescription(e.target.value)} placeholder="Postgres" />
          </Field>
        </div>
        <div className="mt-4">
          <ChoiceField
            label="Attached services"
            hint={
              existing?.default
                ? "Services with no group of their own use the default group too."
                : "A service with any attached group no longer uses the default group: attach default as well to keep it."
            }
          >
            <ChipSelect
              label="Attached services"
              mono
              empty="No services in this project yet."
              value={attached}
              onChange={setAttached}
              options={projectServices.map((s) => ({ value: s, label: s }))}
            />
          </ChoiceField>
        </div>
      </Panel>
      <RulesEditor title="Inbound rules (who may connect to the members)" dir="in" rules={inbound} onChange={setInbound} suggestions={suggestions} />
      <RulesEditor title="Outbound rules (where the members may connect)" dir="out" rules={outbound} onChange={setOutbound} suggestions={suggestions} />
      <Panel title="Preview">
        {previewError ? (
          <Alert tone="warn">{previewError}</Alert>
        ) : !preview ? (
          <span className="text-faint text-xs">Name the group to see what saving it would change.</span>
        ) : preview.changes.length === 0 ? (
          <span className="text-muted text-xs">No service's effective rules change.</span>
        ) : (
          <div className="flex flex-col gap-3">
            {preview.changes.map((c) => (
              <div key={c.service} className="flex flex-col gap-0.5">
                <span className="text-xs">
                  <span className="font-mono font-medium">{c.service}</span>
                  <span className="text-faint">
                    {" "}
                    · {c.tasks} task{c.tasks === 1 ? "" : "s"}
                    {c.nodes.length > 0 && ` on ${c.nodes.join(", ")}`}
                  </span>
                </span>
                <pre className="bg-bg border-line overflow-x-auto rounded-sm border p-1.5 font-mono text-[11px] leading-relaxed">
                  {c.lines.map((l, i) => (
                    <div key={i} className={cn(l.startsWith("+") ? "text-ok" : l.startsWith("-") ? "text-bad" : "text-muted")}>
                      {l}
                    </div>
                  ))}
                </pre>
              </div>
            ))}
          </div>
        )}
      </Panel>
      <p className="text-muted text-xs">
        Peers: <span className="font-mono">environment:self</span> (the member's own environment), <span className="font-mono">service:ENV/NAME</span>,{" "}
        <span className="font-mono">group:NAME</span>, <span className="font-mono">environment:ENV</span>, <span className="font-mono">project:NAME</span>, other
        projects as <span className="font-mono">service:PROJECT/ENV/NAME</span>, an IPv4 address or CIDR, <span className="font-mono">cluster</span> or{" "}
        <span className="font-mono">any</span>. Replies to allowed connections always flow.
      </p>
      {save.error && <Alert>{save.error instanceof ApiError ? save.error.message : "Could not save the group"}</Alert>}
    </form>
  );
}

/** The service page's Security tab: its groups and effective rules. */
export function ServiceSecurityPanel({ path, project, env, name }: { path: string; project: string; env: string; name: string }) {
  const { data, error } = useQuery({
    queryKey: ["service-security", path],
    queryFn: () => api<{ groups: SecurityGroup[]; lines: string[] }>("GET", `${path}/security`),
    refetchInterval: 15_000,
  });
  if (error) return <Alert tone="warn">{error instanceof ApiError ? error.message : "Unavailable"}</Alert>;
  return (
    <div className={cn("flex flex-col", stack)}>
      <Panel
        title="Security groups"
        actions={
          <Link to={"/network/security-groups" as string} className="text-muted hover:text-fg text-xs">
            All groups
          </Link>
        }
      >
        <DataTable
          rows={data?.groups ?? []}
          rowKey={(g) => g.id}
          columns={[
            {
              header: "Group",
              cell: (g) => (
                <Link to={`/network/security-groups/${g.project}/${g.name}` as string} className="hover:text-accent font-mono">
                  {g.name}
                  {g.default && <span className="text-faint font-sans"> (default)</span>}
                </Link>
              ),
            },
            { header: "Inbound", className: "w-1/2", cell: (g) => <RuleList rules={g.inbound} dir="in" /> },
            { header: "Outbound", className: "w-1/3", cell: (g) => <RuleList rules={g.outbound} dir="out" /> },
          ]}
        />
      </Panel>
      <ReachabilityPanel to={`${project}/${env}/${name}`} />
    </div>
  );
}

interface Drop {
  at: string;
  node: string;
  direction: "host" | "in" | "out" | "limit";
  src: string;
  srcName?: string;
  dst?: string;
  dstName?: string;
  protocol: string;
  port: number;
  packets: number;
}

/** The drop log (§8.3): connection attempts a default deny dropped. */
export function DropLogPanel() {
  const nodes = useNodes();
  const { block, dialog } = useBlocker();
  const [direction, setDirection] = useState("");
  const [node, setNode] = useState("");
  const [since, setSince] = useState("1h");
  const q = new URLSearchParams({ since, ...(direction && { direction }), ...(node && { node }) });
  const { data, isLoading, error } = useQuery({
    queryKey: ["firewall", "drops", q.toString()],
    queryFn: () => api<{ items: Drop[]; source: string }>("GET", `/firewall/drops?${q}`),
    refetchInterval: 10_000,
  });
  const who = (ip?: string, name?: string) =>
    ip ? (
      <span>
        <span className="font-mono">{ip}</span>
        {name && <span className="text-muted"> {name}</span>}
      </span>
    ) : null;
  return (
    <Panel
      title="Drop log"
      actions={
        <>
          <Segmented
            label="Direction"
            size="sm"
            value={direction}
            onChange={setDirection}
            options={[
              { value: "", label: "all" },
              { value: "in", label: "inbound", icon: ArrowDownToLine },
              { value: "out", label: "outbound", icon: ArrowUpFromLine },
              { value: "host", label: "host", icon: Server },
              { value: "limit", label: "rate limited", icon: Gauge },
            ]}
          />
          <Select value={node} onChange={setNode} size="sm">
            <option value="">every node</option>
            {(nodes.data ?? []).map((n) => (
              <option key={n.id} value={n.name}>
                {n.name}
              </option>
            ))}
          </Select>
          <Select value={since} onChange={setSince} size="sm">
            <option value="15m">15 min</option>
            <option value="1h">1 hour</option>
            <option value="24h">24 hours</option>
            <option value="168h">7 days</option>
          </Select>
        </>
      }
    >
      {dialog}
      {error && (
        <div className="mb-1.5">
          <Alert tone="warn">{error instanceof ApiError ? error.message : "Unavailable"}</Alert>
        </div>
      )}
      <DataTable
        rows={data?.items ?? []}
        rowKey={(d) => `${d.at}-${d.node}-${d.src}-${d.dst}-${d.port}`}
        empty={!isLoading && <EmptyState icon={ShieldCheck} title="Nothing dropped" />}
        columns={[
          { header: "When", cell: (d) => <span className="text-muted whitespace-nowrap">{new Date(d.at).toLocaleTimeString()}</span> },
          {
            header: "Where",
            cell: (d) => (
              <StatusBadge tone={d.direction === "host" || d.direction === "limit" ? "warn" : "bad"}>
                {d.direction === "host"
                  ? `host ${d.node}`
                  : d.direction === "limit"
                    ? `limit · ${d.node}`
                    : d.direction === "in"
                      ? `in · ${d.node}`
                      : `out · ${d.node}`}
              </StatusBadge>
            ),
          },
          { header: "Source", cell: (d) => who(d.src, d.srcName) },
          {
            header: "Destination",
            className: "w-full",
            cell: (d) => (d.direction === "host" || d.direction === "limit" ? <span className="text-muted">node {d.node}</span> : who(d.dst, d.dstName)),
          },
          { header: "Port", cell: (d) => <span className="font-mono">{`${d.protocol}/${d.port}`}</span> },
          { header: "Packets", cell: (d) => <span className="font-mono">{d.packets}</span> },
          {
            header: "",
            cell: (d) =>
              d.direction === "host" || d.direction === "limit" ? (
                <Button onClick={() => block(d.src, d.node)}>
                  <Ban className="size-3.5" /> Block
                </Button>
              ) : null,
          },
        ]}
      />
    </Panel>
  );
}
