import { useQuery } from "@tanstack/react-query";
import { Layers, Shuffle } from "lucide-react";
import { api } from "@/lib/api";
import { Field, Input, Toggle } from "@/ui/controls";
import { ChoiceCards } from "@/ui/choice";
import { Select } from "@/ui/select";
import { FormSection, FormSections } from "@/ui/Panel";
import { usePortsProblem } from "@/modules/compute/publicPorts";
import { newPortsForm, portsProblem, portsSpec, serverRange,
  publicOf, routingChanges, transport, type PortsForm } from "@/modules/compute/ports/model";
import { PortList } from "@/modules/compute/ports/PortList";
import { useBaseDomain } from "@/modules/databases/Network";
import { NodeLimitEditor } from "./NodeLimits";
import { ResourceFields, resourceError, resourceSummary, type ResourceForm } from "./Resources";

/* The new-service wizard's Network, Resources and Review parts:
   the port list, resources with autoscaling and placement. */

const digits = (v: string) => v.replace(/\D/g, "");

// ── network ──────────────────────────────────────────────────────────────────

export type NetworkForm = PortsForm;

export const networkForm = newPortsForm;

export const networkSpec = portsSpec;

/** The routing the new service's rows ask for (empty: the defaults). */
export const networkRouting = (n: NetworkForm) => routingChanges(n);

/** The domains typed on HTTP rows, added once the service exists. */
export const networkDomains = (n: NetworkForm) =>
  n.host ? [] : n.rows
        .filter((r) => r.protocol === "http" && (r.reach === "url" || (r.reach === "lbip" && r.alsoUrl)))
        .flatMap((r) => r.domains.map((domain) => ({ domain, name: r.name })));

/** The Network step's problem: the form's own, else a load balancer port that is taken or reserved. */
export function useNetworkProblem(n: NetworkForm, project: string): string {
  const portProblem = usePortsProblem(
    project,
    (n.host ? [] : n.rows.filter((r) => r.reach === "lbip")).map((r) => ({ name: r.name, protocol: transport(r.protocol), port: publicOf(r) })),
  );
  return portsProblem(n) || portProblem;
}

export function NetworkStep({
  value,
  onChange,
  project,
  env,
  name,
}: {
  value: NetworkForm;
  onChange: (n: NetworkForm) => void;
  project: string;
  env: string;
  name: string;
}) {
  return <PortList value={value} onChange={onChange} project={project} env={env} service={name} />;
}

// ── resources, scaling and placement ─────────────────────────────────────────

export type ScaleMetric = "cpu" | "memory" | "rps" | "latency";

export interface ScalingForm {
  enabled: boolean;
  min: string;
  max: string;
  metric: ScaleMetric;
  target: string;
}

export interface PlacementForm {
  /** null: any node the project allows. */
  nodes: string[] | null;
  strategy: "spread" | "binpack";
}

export const scalingForm = (): ScalingForm => ({ enabled: false, min: "1", max: "5", metric: "rps", target: "50" });
export const placementForm = (): PlacementForm => ({ nodes: null, strategy: "spread" });

const metricInfo: Record<ScaleMetric, { label: string; unit: string; target: string }> = {
  rps: { label: "Requests per task", unit: "requests/s", target: "50" },
  latency: { label: "p95 latency", unit: "ms", target: "250" },
  cpu: { label: "CPU", unit: "% of the reserved CPU", target: "60" },
  memory: { label: "Memory", unit: "% of the reserved memory", target: "70" },
};

/** The metrics a service can scale on: requests and latency need an HTTP port, CPU and memory a reservation. */
export const scaleMetrics = (n: NetworkForm, r: ResourceForm): ScaleMetric[] => [
  ...(!n.host && n.rows.some((r) => r.protocol === "http") ? (["rps", "latency"] as const) : []),
  ...(r.cpuMode === "reserved" ? (["cpu"] as const) : []),
  ...(r.memoryMode === "reserved" ? (["memory"] as const) : []),
];

export function resourcesError(r: ResourceForm, s: ScalingForm, p: PlacementForm, metrics: ScaleMetric[]): string {
  const e = resourceError(r);
  if (e) return e;
  if (s.enabled) {
    if (!metrics.includes(s.metric)) return "Pick what autoscaling follows";
    if (!(Number(s.min) >= 1 && Number(s.max) <= 100 && Number(s.min) <= Number(s.max)))
      return "Autoscaling: at least 1 task, at most 100, and the minimum no more than the maximum";
    if (!(Number(s.target) > 0)) return "Autoscaling: give a target above 0";
  }
  if (p.nodes !== null && p.nodes.length === 0) return "Pick at least one node, or allow any";
  return "";
}

/** The autoscaling policy to create (null: none). */
export const scalingPolicy = (s: ScalingForm) =>
  s.enabled
    ? {
        enabled: true,
        min: Number(s.min),
        max: Number(s.max),
        metric: s.metric,
        target: Number(s.target),
        scaleOutCooldown: 60,
        scaleInCooldown: 300,
        scaleInChecks: 4,
      }
    : null;

export function ResourcesStep({
  resources,
  scaling,
  placement,
  metrics,
  projectNodes,
  onResources,
  onScaling,
  onPlacement,
}: {
  resources: ResourceForm;
  scaling: ScalingForm;
  placement: PlacementForm;
  metrics: ScaleMetric[];
  projectNodes: string[];
  onResources: (r: ResourceForm) => void;
  onScaling: (s: ScalingForm) => void;
  onPlacement: (p: PlacementForm) => void;
}) {
  return (
    <FormSections>
      <FormSection title="Resources per task" description="The CPU and memory of each task.">
        <ResourceFields value={resources} onChange={onResources} />
      </FormSection>
      <FormSection title="Autoscaling" description="Whether the task count follows the load.">
        <Toggle
          checked={scaling.enabled}
          disabled={metrics.length === 0}
          onChange={(enabled) => {
            const metric = metrics.includes(scaling.metric) ? scaling.metric : metrics[0]!;
            onScaling({ ...scaling, enabled, metric, target: metric === scaling.metric ? scaling.target : metricInfo[metric].target });
          }}
          label="Add and remove tasks with the load"
          hint={
            metrics.length === 0
              ? "Needs an HTTP port (to follow requests or latency) or reserved CPU or memory (to follow their use)."
              : "The task count of the Basics step is where it starts."
          }
        />
        {scaling.enabled && (
          <div className="flex flex-wrap items-start gap-1.5">
            <Field label="Fewest tasks">
              <Input type="number" min={0} presets={[1, 2, 3]} value={scaling.min} onChange={(e) => onScaling({ ...scaling, min: digits(e.target.value) })} inputMode="numeric" className="w-20" />
            </Field>
            <Field label="Most tasks">
              <Input type="number" min={1} presets={[3, 5, 10]} value={scaling.max} onChange={(e) => onScaling({ ...scaling, max: digits(e.target.value) })} inputMode="numeric" className="w-20" />
            </Field>
            <Field label="Follows">
              <Select
                value={scaling.metric}
                onChange={(v) => {
                  const m = v as ScaleMetric;
                  onScaling({ ...scaling, metric: m, target: metricInfo[m].target });
                }}
                options={metrics.map((m) => ({ value: m, label: metricInfo[m].label }))}
                className="w-48"
              />
            </Field>
            <Field label={`Target (${metricInfo[scaling.metric].unit})`}>
              <Input
                type="number" min={0} step={5} presets={[50, 70, 80]} value={scaling.target}
                onChange={(e) => onScaling({ ...scaling, target: e.target.value.replace(/[^0-9.]/g, "") })}
                inputMode="decimal"
                className="w-24"
              />
            </Field>
          </div>
        )}
      </FormSection>
      <FormSection title="Placement" description="Which nodes the tasks may run on, and how they are spread.">
        <NodeLimitEditor
          value={placement.nodes}
          onChange={(nodes) => onPlacement({ ...placement, nodes })}
          limit={projectNodes}
          anyLabel={projectNodes.length ? "Any node the project allows" : "Any schedulable node"}
        />
        <ChoiceCards
          label="Spreading"
          value={placement.strategy}
          onChange={(strategy) => onPlacement({ ...placement, strategy })}
          options={[
            {
              value: "spread",
              title: "Spread",
              description: "Tasks go to different nodes, so one node failing takes down as few as possible.",
              icon: Shuffle,
            },
            {
              value: "binpack",
              title: "Pack",
              description: "Tasks fill as few nodes as possible, leaving the others free.",
              icon: Layers,
            },
          ]}
        />
      </FormSection>
    </FormSections>
  );
}

// ── review ───────────────────────────────────────────────────────────────────

interface Ingress {
  nodes: { name: string; address: string }[];
  base: string;
}

/** The addresses the service will have, by port. */
export function AddressesPreview({
  n,
  project,
  env,
  name,
}: {
  n: NetworkForm;
  project: string;
  env: string;
  name: string;
}) {
  const ingress = useQuery({
    queryKey: ["ingress", project],
    queryFn: () => api<Ingress>("GET", `/projects/${encodeURIComponent(project)}/ingress`),
    enabled: !!project,
    retry: false,
  });
  const fallback = useBaseDomain();
  const base = ingress.data?.base || fallback || "localhost";
  const lb = ingress.data?.nodes.length
    ? `the project's load balancer (${ingress.data.nodes.map((x) => x.name).join(", ")})`
    : "the shared load balancer (the controller and edge nodes)";
  if (n.rows.length === 0) return <span className="text-faint">No port</span>;
  const firstHttp = n.rows.find((r) => r.protocol === "http");
  const reach = (r: NetworkForm["rows"][number]) => (n.host ? "server" : r.reach);
  const url = (r: NetworkForm["rows"][number]) =>
    r.generated ? `https://${r.label || `${name || "NAME"}${r === firstHttp ? "" : `-${r.name}`}-${env}-${project}`}.${base}` : "";
  const address = (r: NetworkForm["rows"][number]) => {
    const urls = [url(r), ...r.domains.map((d) => `https://${d}`)].filter(Boolean);
    switch (reach(r)) {
      case "server":
        return `${r.protocol}://<server IP>:${serverRange(r, n.host)}`;
      case "private":
        return `${name || "NAME"}.${env}.${project}.syncloud.internal:${r.container} (private)`;
      case "lbip":
        return [
          `${r.protocol}://${base}:${publicOf(r) || "<automatic port>"}${r.tls ? " (TLS at the load balancer)" : ""}${r.proxyProtocol ? " (PROXY protocol)" : ""}`,
          ...(r.protocol === "http" && r.alsoUrl ? urls : []),
        ].join(", ");
      default:
        return urls.join(", ") || "no address yet";
    }
  };
  const onServer = n.rows.every((r) => reach(r) === "server");
  return (
    <span className="flex flex-col gap-0.5">
      {n.rows.map((r) => (
        <span key={r.id} className="font-mono break-all">
          {r.name}: {address(r)}
        </span>
      ))}
      <span className="text-faint">{onServer ? "Served by the server itself." : <>Served by {lb}.</>}</span>
    </span>
  );
}

export function healthSummary(n: NetworkForm) {
  const h = n.health;
  const first = n.rows.find((r) => r.name === h.port) ?? n.rows[0];
  if (!first || h.type === "none") return "none";
  if (h.type === "cmd") return `command: ${h.command.trim()}`;
  return h.type === "http" ? `HTTP ${h.path} on ${first.name}` : `TCP connect to ${first.name}`;
}

export function scalingSummary(s: ScalingForm) {
  if (!s.enabled) return "off";
  const m = metricInfo[s.metric];
  const label = s.metric === "cpu" ? "CPU" : m.label.toLowerCase();
  const target = m.unit.startsWith("%") ? `${s.target}${m.unit}` : `${s.target} ${m.unit}`;
  return `${s.min}–${s.max} tasks, following ${label} (target ${target})`;
}

export function placementSummary(p: PlacementForm) {
  const where = p.nodes === null ? "any allowed node" : `only ${p.nodes.join(", ")}`;
  return `${where}, ${p.strategy === "spread" ? "spread over nodes" : "packed onto few nodes"}`;
}

export { resourceSummary };
