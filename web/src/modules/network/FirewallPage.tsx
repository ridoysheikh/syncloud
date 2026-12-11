import { useEffect, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Globe, ListChecks, Pencil, Plus, Shield, Trash2, X } from "lucide-react";
import { api, ApiError } from "@/lib/api";
import { useNodes } from "@/lib/nodes";
import { PageHeader } from "@/ui/PageHeader";
import { Panel } from "@/ui/Panel";
import { DataTable } from "@/ui/DataTable";
import { EmptyState } from "@/ui/EmptyState";
import { Alert, Button, Field, IconButton, Input, StatusBadge } from "@/ui/controls";
import { cn, stack } from "@/ui/cn";
import { DropLogPanel } from "./SecurityGroups";
import { BlocksPanel, SSHAccessPanel } from "./HostFirewall";
import { NodePicker } from "@/entities/nodes";
import { ChoiceCards, ChoiceField } from "@/ui/choice";
import { confirmAction } from "@/ui/dialogs";
import { Select } from "@/ui/select";
import { PickList, PickOne } from "@/ui/PickList";
import { portOptions, useAddressOptions, validatePorts, validateRuleSource } from "./addresses";

interface Rule {
  id?: string;
  protocol: "tcp" | "udp" | "icmp" | "any";
  ports: string;
  sources: string[];
  description: string;
}

interface Policy {
  id: string;
  name: string;
  description: string;
  targets: string[];
  rules: Rule[];
  updatedAt: string;
}

interface Effective {
  enabled: boolean;
  rules: Rule[];
  clusterSources: string[];
  ruleset: string;
}

const key = ["firewall", "policies"];

function ruleLabel(r: Rule) {
  return `${r.protocol}${r.ports ? ` ${r.ports}` : ""}`;
}

/** Host firewall policies and each node's effective rules (§8.3). */
export function FirewallPage() {
  const qc = useQueryClient();
  const { data: policies = [], isLoading } = useQuery({
    queryKey: key,
    queryFn: async () => (await api<{ items: Policy[] }>("GET", "/firewall/policies")).items,
  });
  const nodes = useNodes();
  const nodeName = (id: string) => (id === "*" ? "all nodes" : (nodes.data?.find((n) => n.id === id)?.name ?? id));
  const del = useMutation({
    mutationFn: (id: string) => api("DELETE", `/firewall/policies/${id}`),
    onSuccess: () => qc.invalidateQueries({ queryKey: key }),
  });

  return (
    <div className={cn("flex flex-col", stack)}>
      <PageHeader
        crumbs={["Network"]}
        title="Firewall"
        actions={
          <Link to={"/network/firewall/policies/new" as string}>
            <Button variant="primary">
              <Plus className="size-3.5" /> New policy
            </Button>
          </Link>
        }
      />
      <Alert tone="info">
        Inbound traffic on public interfaces is denied unless a rule allows it. The private network, established connections, WireGuard
        between nodes and essential ICMP are always allowed; the controller also keeps HTTP, HTTPS and the agent gateway open. Nodes roll a
        change back by themselves if they lose the controller within 60 seconds.
      </Alert>
      <Panel title="Host policies">
        <DataTable
          rows={policies}
          rowKey={(p) => p.id}
          empty={!isLoading && <EmptyState icon={Shield} title="No policies" />}
          columns={[
            {
              header: "Policy",
              cell: (p) => (
                <div className="flex flex-col py-1">
                  <span className="font-medium">{p.name}</span>
                  {p.description && <span className="text-faint">{p.description}</span>}
                </div>
              ),
            },
            { header: "Applies to", cell: (p) => <span className="text-muted">{p.targets.map(nodeName).join(", ")}</span> },
            {
              header: "Allows",
              className: "w-full",
              cell: (p) => (
                <div className="flex flex-col gap-0.5 py-1">
                  {p.rules.length === 0 && <span className="text-faint">nothing</span>}
                  {p.rules.map((r, i) => (
                    <span key={i}>
                      <span className="font-mono">{ruleLabel(r)}</span>
                      <span className="text-muted"> from {r.sources.length ? r.sources.join(", ") : "anywhere"}</span>
                      {r.description && <span className="text-faint"> · {r.description}</span>}
                    </span>
                  ))}
                </div>
              ),
            },
            {
              header: "",
              cell: (p) => (
                <div className="flex">
                  <Link to={`/network/firewall/policies/${p.id}` as string}>
                    <IconButton label="Edit">
                      <Pencil className="size-3.5" />
                    </IconButton>
                  </Link>
                  <IconButton label="Delete" onClick={async () => (await confirmAction(`Delete policy ${p.name}? Its ports close on every node it targets.`)) && del.mutate(p.id)}>
                    <Trash2 className="size-3.5" />
                  </IconButton>
                </div>
              ),
            },
          ]}
        />
      </Panel>
      <SSHAccessPanel />
      <BlocksPanel />
      <EffectiveRules nodes={nodes.data ?? []} />
      <DropLogPanel />
    </div>
  );
}

function EffectiveRules({ nodes }: { nodes: { id: string; name: string }[] }) {
  const [node, setNode] = useState("");
  const id = node || nodes[0]?.id || "";
  const { data, error } = useQuery({
    queryKey: ["firewall", "effective", id],
    queryFn: () => api<Effective>("GET", `/firewall/nodes/${id}/effective`),
    enabled: !!id,
  });
  const [raw, setRaw] = useState(false);
  const nodeName = nodes.find((n) => n.id === id)?.name ?? "";
  const counters = useQuery({
    queryKey: ["firewall", "counters", nodeName],
    queryFn: async () => (await api<{ items: { id: string; packets: number }[] }>("GET", `/firewall/counters?node=${nodeName}`)).items,
    enabled: !!nodeName,
    refetchInterval: 15_000,
  });
  const hitsOf = (rid?: string) => counters.data?.find((c) => c.id === rid)?.packets ?? 0;
  const denied = hitsOf("default deny");
  return (
    <Panel
      title={`Effective rules${denied ? ` · ${denied.toLocaleString()} packets denied` : ""}`}
      actions={
        <>
          <Select value={id} onChange={setNode} size="sm">
            {nodes.map((n) => (
              <option key={n.id} value={n.id}>
                {n.name}
              </option>
            ))}
          </Select>
          <Button variant="ghost" onClick={() => setRaw(!raw)}>
            {raw ? "Rules" : "nftables"}
          </Button>
        </>
      }
    >
      {error ? (
        <Alert tone="warn">{error instanceof ApiError ? error.message : "Unavailable"}</Alert>
      ) : raw ? (
        <pre className="bg-bg border-line text-muted max-h-96 overflow-auto rounded-sm border p-2 font-mono text-[11px] leading-relaxed">{data?.ruleset}</pre>
      ) : (
        <DataTable
          rows={data?.rules ?? []}
          rowKey={(r) => r.id ?? ruleLabel(r)}
          empty={data && !data.enabled && <EmptyState icon={Shield} title="Host firewall disabled on this controller" />}
          columns={[
            {
              header: "Source of rule",
              cell: (r) =>
                r.id?.startsWith("builtin:") ? <StatusBadge tone="neutral">built-in</StatusBadge> : <span className="font-mono text-muted">{r.id}</span>,
            },
            { header: "Allows", cell: (r) => <span className="font-mono">{ruleLabel(r)}</span> },
            { header: "From", className: "w-full", cell: (r) => <span className="text-muted">{r.sources.length ? r.sources.join(", ") : "anywhere"}</span> },
            { header: "Description", cell: (r) => <span className="text-faint">{r.description || "—"}</span> },
            { header: "Hits", cell: (r) => <span className="text-muted font-mono">{hitsOf(r.id).toLocaleString()}</span> },
          ]}
        />
      )}
    </Panel>
  );
}

const emptyRule = (): Rule => ({ protocol: "tcp", ports: "", sources: [], description: "" });

/** Create or edit a host firewall policy, as a full page. */
export function FirewallPolicyPage() {
  const { id } = useParams({ strict: false }) as { id?: string };
  const isNew = !id;
  const navigate = useNavigate();
  const qc = useQueryClient();
  const { data: policies } = useQuery({
    queryKey: key,
    queryFn: async () => (await api<{ items: Policy[] }>("GET", "/firewall/policies")).items,
  });
  const nodes = useNodes().data ?? [];
  const { options: sourceOptions } = useAddressOptions({ cluster: true, exclude: ["blocked", "attempt"] });
  const policy = policies?.find((p) => p.id === id);
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [targets, setTargets] = useState<string[]>(["*"]);
  const [rules, setRules] = useState<Rule[]>([emptyRule()]);
  const [loaded, setLoaded] = useState(false);
  useEffect(() => {
    if (policy && !loaded) {
      setName(policy.name);
      setDescription(policy.description);
      setTargets(policy.targets);
      setRules(policy.rules.length ? policy.rules : [emptyRule()]);
      setLoaded(true);
    }
  }, [policy, loaded]);
  const back = () => navigate({ to: "/network/firewall" as string });
  const save = useMutation({
    mutationFn: () => {
      const body = { name, description, targets, rules };
      return policy ? api("PUT", `/firewall/policies/${policy.id}`, body) : api("POST", "/firewall/policies", body);
    },
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["firewall"] });
      void back();
    },
  });
  const setRule = (i: number, patch: Partial<Rule>) => setRules(rules.map((r, j) => (i === j ? { ...r, ...patch } : r)));
  const all = targets.includes("*");
  if (!isNew && policies && !policy) {
    return (
      <div className={cn("flex flex-col", stack)}>
        <PageHeader crumbs={["Network", "Firewall"]} title="Policy not found" />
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
        crumbs={["Network", "Firewall"]}
        title={isNew ? "New host policy" : policy?.name ?? "Host policy"}
        actions={
          <>
            <Button variant="ghost" onClick={back}>
              Cancel
            </Button>
            <Button type="submit" variant="primary" disabled={save.isPending || !name}>
              {save.isPending ? "Saving…" : "Save and apply"}
            </Button>
          </>
        }
      />
      <Panel title="Policy">
        <div className="flex max-w-4xl flex-col gap-4">
          <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
            <Field label="Name">
              <Input value={name} onChange={(e) => setName(e.target.value)} placeholder="office-ssh" className="font-mono" autoFocus={isNew} />
            </Field>
            <Field label="Description">
              <Input value={description} onChange={(e) => setDescription(e.target.value)} />
            </Field>
          </div>
          <ChoiceField label="Applies to">
            <div className="flex flex-col gap-2">
              <ChoiceCards
                label="Applies to"
                value={all ? "all" : "some"}
                onChange={(v) => setTargets(v === "all" ? ["*"] : [])}
                options={[
                  { value: "all", title: "All nodes", description: "Every node, including ones that join later.", icon: Globe },
                  { value: "some", title: "Some nodes", description: "Only the nodes picked below.", icon: ListChecks },
                ]}
              />
              {!all && (
                <NodePicker
                  value={targets.map((id) => nodes.find((n) => n.id === id)?.name ?? id)}
                  onChange={(names) => setTargets(names.map((name) => nodes.find((n) => n.name === name)?.id ?? name))}
                />
              )}
            </div>
          </ChoiceField>
        </div>
      </Panel>
      <Panel title="Allow inbound (on the nodes' public addresses)">
        <div className="flex flex-col gap-1.5">
          {rules.map((r, i) => (
            <div
              key={i}
              className="border-line grid grid-cols-1 items-center gap-1.5 border-b pb-3 md:grid-cols-[5.5rem_11rem_1fr_1fr_auto] md:border-b-0 md:pb-0"
            >
              <Select
                value={r.protocol}
                onChange={(v) => setRule(i, { protocol: v as Rule["protocol"], ports: "" })}
                size="sm"
              >
                <option value="tcp">TCP</option>
                <option value="udp">UDP</option>
                <option value="icmp">ICMP</option>
                <option value="any">Any</option>
              </Select>
              <PickOne
                label="Port"
                size="sm"
                value={r.ports}
                disabled={r.protocol === "icmp" || r.protocol === "any"}
                onChange={(ports) => setRule(i, { ports })}
                options={portOptions}
                validate={validatePorts}
                customLabel="Port or range"
                customPlaceholder="8000-8100"
                searchPlaceholder="Search ports or services…"
                none={r.protocol === "tcp" || r.protocol === "udp" ? { label: "All ports", value: "" } : undefined}
                placeholder={r.protocol === "tcp" || r.protocol === "udp" ? "All ports" : "all"}
              />
              <PickList
                label="Allowed sources"
                value={r.sources}
                onChange={(sources) => setRule(i, { sources })}
                options={sourceOptions}
                validate={validateRuleSource}
                customLabel="IP or CIDR"
                customPlaceholder="203.0.113.0/24"
                searchPlaceholder="Search known addresses…"
                empty="anywhere"
              />
              <Input value={r.description} onChange={(e) => setRule(i, { description: e.target.value })} placeholder="description" className="h-7" />
              <IconButton label="Remove rule" onClick={() => setRules(rules.filter((_, j) => j !== i))}>
                <X className="size-3.5" />
              </IconButton>
            </div>
          ))}
          <div>
            <Button variant="ghost" onClick={() => setRules([...rules, emptyRule()])}>
              <Plus className="size-3.5" /> Add rule
            </Button>
          </div>
          <p className="text-faint text-xs">
            Everything else on public interfaces is denied. Nodes apply a change at once and roll it back by themselves if they lose the
            controller within 60 seconds.
          </p>
        </div>
      </Panel>
      {save.error && <Alert>{save.error instanceof ApiError ? save.error.message : "Could not save"}</Alert>}
    </form>
  );
}
