import {
  useEffect,
  useMemo,
  useState,
  type FormEvent,
} from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useNavigate, useParams } from "@tanstack/react-router";
import {
  Activity,
  Archive,
  ArrowDown,
  ArrowLeftRight,
  ArrowUp,
  BellRing,
  Boxes,
  Code,
  Database,
  Gauge,
  Globe,
  Hammer,
  HardDrive,
  HeartPulse,
  Rocket,
  ScrollText,
  Server,
  ShieldAlert,
  Timer,
  Info,
  Siren,
  TriangleAlert,
} from "lucide-react";
import { api, ApiError } from "@/lib/api";
import { useProjects, useServices } from "@/lib/workloads";
import { PageHeader } from "@/ui/PageHeader";
import { FormSection, FormSections } from "@/ui/Panel";
import { Alert, Button, Field, Input, Toggle } from "@/ui/controls";
import { ChipSelect, ChoiceCards, ChoiceField, Segmented } from "@/ui/choice";
import { cn, stack } from "@/ui/cn";
import {
  describeRule,
  useAlertChannels,
  useAlertRules,
  type AlertRule,
} from "./AlertsPage";
import { Select } from "@/ui/select";


const typeIcons: Record<string, typeof Activity> = {
  metric: Activity,
  log: ScrollText,
  health: HeartPulse,
  deployment: Rocket,
  node: Server,
  build: Hammer,
  job: Timer,
  promql: Code,
  node_overload: Gauge,
  database_failover: ArrowLeftRight,
  database_health: Database,
  system_component: Boxes,
  backup: Archive,
  certificate: ShieldAlert,
  controller_disk: HardDrive,
  protection: ShieldAlert,
  lb_failover: Globe,
  standby: Server,
  availability: ShieldAlert,
};

const types: { id: string; title: string; text: string }[] = [
  {
    id: "metric",
    title: "Service metric",
    text: "Error rate, latency, request rate, CPU or memory crosses a threshold",
  },
  {
    id: "log",
    title: "Log pattern",
    text: "Too many lines containing a text or with a level",
  },
  {
    id: "health",
    title: "Service health",
    text: "A service turns degraded or down",
  },
  {
    id: "deployment",
    title: "Failed deployment",
    text: "A rollout fails or is rolled back",
  },
  {
    id: "node",
    title: "Node down",
    text: "A node stops reporting or its network fails",
  },
  { id: "build", title: "Failed build", text: "A Git build fails" },
  { id: "job", title: "Failed job", text: "A job run fails or times out" },
  {
    id: "promql",
    title: "PromQL",
    text: "Any VictoriaMetrics query crosses a threshold",
  },
];

/** What the platform itself does. */
const platformTypes: { id: string; title: string; text: string }[] = [
  {
    id: "node_overload",
    title: "Node overload",
    text: "A node's CPU, memory or disk stays above a threshold",
  },
  {
    id: "database_failover",
    title: "Database failover",
    text: "A managed database gets a new primary",
  },
  {
    id: "database_health",
    title: "Database health",
    text: "A managed database turns degraded or down",
  },
  {
    id: "system_component",
    title: "System component",
    text: "Traefik, the registry, metrics, logs or the Git server stop",
  },
  {
    id: "backup",
    title: "Backups",
    text: "A controller backup fails, or none succeeds for hours",
  },
  {
    id: "certificate",
    title: "Certificates",
    text: "A certificate is about to expire or can't be renewed",
  },
  {
    id: "controller_disk",
    title: "Controller disk",
    text: "The controller's data disk fills up",
  },
  {
    id: "protection",
    title: "Data at risk",
    text: "Something is not backed up to the recovery storage",
  },
  {
    id: "lb_failover",
    title: "Load balancer failover",
    text: "A followed name or a floating IP cannot be kept on a healthy load balancer",
  },
  {
    id: "standby",
    title: "Standby controller",
    text: "A standby controller does not have the latest changes",
  },
  {
    id: "availability",
    title: "Availability at risk",
    text: "A new weak point would cause an outage (Monitoring → Readiness)",
  },
];

/** Thresholds of the platform types: unit and default. */
const platformThreshold: Record<string, { label: string; hint: string; def: number }> = {
  node_overload: { label: "Above", hint: "percent", def: 90 },
  backup: { label: "No success for", hint: "hours", def: 26 },
  certificate: { label: "Expires within", hint: "days", def: 14 },
  controller_disk: { label: "Above", hint: "percent full", def: 85 },
};

const eventTypes = ["deployment", "build", "job", "database_failover"];

/** A rule switched to another type gets that type's defaults. */
function withType(r: AlertRule, type: string): AlertRule {
  const x: AlertRule = { ...r, type };
  const p = platformThreshold[type];
  if (p) x.threshold = p.def;
  if (type === "node_overload") {
    x.metric = "cpu";
    x.windowSeconds = 600;
  } else if (type === "metric") {
    x.metric = "error_rate";
    x.threshold = 5;
    x.windowSeconds = 300;
  }
  if (!["metric", "log", "health", "deployment", "build", "job"].includes(type)) x.service = "";
  if (!["metric", "log", "health", "deployment", "build", "job", "database_failover", "database_health"].includes(type)) {
    x.project = "";
    x.environment = "";
  }
  return x;
}

const metricUnits: Record<string, string> = {
  error_rate: "% of requests answered 5xx",
  latency: "ms, p95",
  rps: "requests/s",
  cpu: "% of one core, average per task",
  memory: "% of the memory limit, busiest task",
};

const blank: AlertRule = {
  id: "",
  name: "",
  enabled: true,
  type: "metric",
  severity: "warning",
  metric: "error_rate",
  op: ">",
  threshold: 5,
  windowSeconds: 300,
  forSeconds: 60,
  repeatHours: 12,
  channels: [],
};

/** Create or edit an alert rule, as a full page. */
export function AlertRulePage() {
  const { id } = useParams({ strict: false }) as { id?: string };
  const isNew = !id || id === "new";
  const navigate = useNavigate();
  const qc = useQueryClient();
  const rules = useAlertRules();
  const { data: channels = [] } = useAlertChannels();
  const { data: projects = [] } = useProjects();
  const { data: services = [] } = useServices();
  const [r, setR] = useState<AlertRule>(blank);
  const existing = rules.data?.items.find((x) => x.id === id);
  useEffect(() => {
    if (existing) setR({ ...blank, ...existing });
  }, [existing]);
  const set = <K extends keyof AlertRule>(k: K, v: AlertRule[K]) =>
    setR((x) => ({ ...x, [k]: v }));
  const envs = useMemo(
    () => projects.find((p) => p.name === r.project)?.environments ?? [],
    [projects, r.project],
  );
  const svcNames = useMemo(
    () =>
      [
        ...new Set(
          services
            .filter(
              (s) =>
                (!r.project || s.project === r.project) &&
                (!r.environment || s.environment === r.environment),
            )
            .map((s) => s.name),
        ),
      ].sort(),
    [services, r.project, r.environment],
  );
  const save = useMutation({
    mutationFn: () =>
      api(
        isNew ? "POST" : "PUT",
        isNew ? "/alerts/rules" : `/alerts/rules/${id}`,
        r,
      ),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["alerts"] });
      void navigate({
        to: "/monitoring/alerts" as string,
        search: { tab: "rules" } as never,
      });
    },
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    save.mutate();
  };
  const thresholded =
    r.type === "metric" || r.type === "log" || r.type === "promql";
  const platform = platformThreshold[r.type];
  const projectScoped = ["metric", "log", "health", "deployment", "build", "job", "database_failover", "database_health"].includes(r.type);
  const serviceScoped = ["metric", "log", "health", "deployment", "build", "job"].includes(r.type);
  const scoped = projectScoped;
  const d = describeRule(r);

  if (!isNew && rules.isSuccess && !existing) {
    return (
      <div className={cn("flex flex-col", stack)}>
        <PageHeader crumbs={["Monitoring", "Alerts"]} title="Rule not found" />
      </div>
    );
  }
  return (
    <form onSubmit={submit} className={cn("flex flex-col", stack)}>
      <PageHeader
        crumbs={["Monitoring", "Alerts"]}
        title={isNew ? "New alert rule" : r.name || "Alert rule"}
        actions={
          <>
            <Button
              variant="ghost"
              onClick={() =>
                navigate({
                  to: "/monitoring/alerts" as string,
                  search: { tab: "rules" } as never,
                })
              }
            >
              Cancel
            </Button>
            <Button
              type="submit"
              variant="primary"
              disabled={!r.name.trim() || save.isPending}
            >
              <BellRing className="size-3.5" />{" "}
              {isNew ? "Create rule" : "Save rule"}
            </Button>
          </>
        }
      />
      <FormSections className="max-w-5xl">
        <FormSection title="What to watch">
          <div className="flex flex-col gap-1.5">
            <span className="text-muted text-xs font-semibold">Services</span>
            <ChoiceCards
              label="Service checks"
              value={r.type}
              onChange={(v) => setR((x) => withType(x, v))}
              options={types.map((t) => ({
                value: t.id,
                title: t.title,
                description: t.text,
                icon: typeIcons[t.id],
              }))}
            />
          </div>
          <div className="flex flex-col gap-1.5">
            <span className="text-muted text-xs font-semibold">Platform</span>
            <ChoiceCards
              label="Platform checks"
              value={r.type}
              onChange={(v) => setR((x) => withType(x, v))}
              options={platformTypes.map((t) => ({
                value: t.id,
                title: t.title,
                description: t.text,
                icon: typeIcons[t.id],
              }))}
            />
          </div>
        </FormSection>

        {(scoped || r.type === "promql" || platform) && (
          <FormSection title="Condition">
            {scoped && (
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                <Field label="Project" hint="Empty: every project">
                  <Select
                    value={r.project ?? ""}
                    onChange={(v) =>
                      setR((x) => ({
                        ...x,
                        project: v,
                        environment: "",
                        service: "",
                      }))
                    }
                    className="w-full"
                  >
                    <option value="">any project</option>
                    {projects.map((p) => (
                      <option key={p.name}>{p.name}</option>
                    ))}
                  </Select>
                </Field>
                <Field label="Environment">
                  <Select
                    value={r.environment ?? ""}
                    onChange={(v) => set("environment", v)}
                    disabled={!r.project}
                    className="w-full"
                  >
                    <option value="">any environment</option>
                    {envs.map((e) => (
                      <option key={e}>{e}</option>
                    ))}
                  </Select>
                </Field>
                <Field label="Service">
                  <Select
                    value={r.service ?? ""}
                    onChange={(v) => set("service", v)}
                    disabled={!serviceScoped}
                    className="w-full"
                  >
                    <option value="">any service</option>
                    {svcNames.map((s) => (
                      <option key={s}>{s}</option>
                    ))}
                  </Select>
                </Field>
              </div>
            )}
            {r.type === "metric" && (
              <Field label="Metric" hint={metricUnits[r.metric ?? ""]}>
                <Select
                  value={r.metric}
                  onChange={(v) => set("metric", v)}
                  className="w-full"
                >
                  <option value="error_rate">5xx error rate</option>
                  <option value="latency">p95 latency</option>
                  <option value="rps">Request rate</option>
                  <option value="cpu">CPU</option>
                  <option value="memory">Memory</option>
                </Select>
              </Field>
            )}
            {r.type === "promql" && (
              <Field
                label="Query"
                hint="Each series it returns is an alert instance."
              >
                <Input
                  value={r.query ?? ""}
                  onChange={(e) => set("query", e.target.value)}
                  className="font-mono"
                  placeholder='sum(rate(traefik_service_requests_total{code=~"5.."}[5m]))'
                />
              </Field>
            )}
            {r.type === "log" && (
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <Field label="Containing" hint="Case-insensitive text">
                  <Input
                    value={r.text ?? ""}
                    onChange={(e) => set("text", e.target.value)}
                    className="font-mono"
                    placeholder="timeout"
                  />
                </Field>
                <Field label="Level">
                  <Select
                    value={r.level ?? ""}
                    onChange={(v) => set("level", v)}
                    className="w-full"
                  >
                    <option value="">any level</option>
                    <option value="error">error</option>
                    <option value="warn">warn</option>
                    <option value="fatal">fatal</option>
                  </Select>
                </Field>
              </div>
            )}
            {r.type === "node_overload" && (
              <Field label="Resource">
                <Select
                  value={r.metric ?? "cpu"}
                  onChange={(v) => set("metric", v)}
                  className="w-full"
                >
                  <option value="cpu">CPU (average over the window)</option>
                  <option value="memory">Memory (the whole window)</option>
                  <option value="disk">Disk (now)</option>
                </Select>
              </Field>
            )}
            {platform && (
              <div className="grid grid-cols-2 gap-3 sm:grid-cols-3">
                <Field label={platform.label} hint={platform.hint}>
                  <Input
                    type="number"
                    step="any"
                    min={1}
                    value={r.threshold}
                    onChange={(e) => set("threshold", Number(e.target.value))}
                  />
                </Field>
                {r.type === "node_overload" && r.metric !== "disk" && (
                  <Field label="Over" hint="minutes">
                    <Input
                      type="number"
                      min={1}
                      unit="min" presets={[1, 5, 15, 60]} value={(r.windowSeconds ?? 300) / 60}
                      onChange={(e) =>
                        set("windowSeconds", Math.round(Number(e.target.value) * 60))
                      }
                    />
                  </Field>
                )}
              </div>
            )}
            {thresholded && (
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                <ChoiceField label={r.type === "log" ? "Lines" : "Is"}>
                  <Segmented
                    label={r.type === "log" ? "Lines" : "Is"}
                    value={r.op === "<" ? "<" : ">"}
                    onChange={(v) => set("op", v)}
                    options={[
                      { value: ">", label: "above", icon: ArrowUp },
                      { value: "<", label: "below", icon: ArrowDown },
                    ]}
                  />
                </ChoiceField>
                <Field label="Threshold">
                  <Input
                    type="number"
                    step="any"
                    value={r.threshold}
                    onChange={(e) => set("threshold", Number(e.target.value))}
                  />
                </Field>
                <Field label="Over" hint="minutes">
                  <Input
                    type="number"
                    min={1}
                    unit="min" presets={[1, 5, 15, 60]} value={(r.windowSeconds ?? 300) / 60}
                    onChange={(e) =>
                      set(
                        "windowSeconds",
                        Math.round(Number(e.target.value) * 60),
                      )
                    }
                  />
                </Field>
              </div>
            )}
          </FormSection>
        )}

        <FormSection title="Notify">
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
            <Field label="Name">
              <Input
                value={r.name}
                onChange={(e) => set("name", e.target.value)}
                placeholder="web 5xx"
                autoFocus={isNew}
              />
            </Field>
            <ChoiceField label="Severity">
              <Segmented
                label="Severity"
                value={r.severity}
                onChange={(v) => set("severity", v)}
                options={[
                  { value: "info", label: "info", icon: Info },
                  { value: "warning", label: "warning", icon: TriangleAlert },
                  { value: "critical", label: "critical", icon: Siren },
                ]}
              />
            </ChoiceField>
            {!eventTypes.includes(r.type) && (
              <Field label="Fire after" hint="seconds the condition must hold">
                <Input
                  type="number"
                  min={0}
                  unit="s" presets={[{ value: 60, label: "1 min" }, { value: 300, label: "5 min" }, { value: 600, label: "10 min" }, { value: 900, label: "15 min" }]} value={r.forSeconds}
                  onChange={(e) => set("forSeconds", Number(e.target.value))}
                />
              </Field>
            )}
          </div>
          {!eventTypes.includes(r.type) && (
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
              <Field label="Remind every" hint="hours while it fires; 0 = never">
                <Input
                  type="number"
                  min={0}
                  max={168}
                  unit="h" presets={[{ value: 0, label: "never" }, 1, 4, 24]} value={r.repeatHours ?? 0}
                  onChange={(e) => set("repeatHours", Number(e.target.value))}
                />
              </Field>
            </div>
          )}
          <ChoiceField label="Channels">
            <ChipSelect
              label="Channels"
              empty="No channels yet: alerts only appear in the history."
              value={r.channels}
              onChange={(v) => set("channels", v)}
              options={channels.map((c) => ({
                value: c.id,
                label: (
                  <>
                    {c.name} <span className="text-faint">{c.type}</span>
                  </>
                ),
              }))}
            />
          </ChoiceField>
          <Toggle
            checked={r.enabled}
            onChange={(v) => set("enabled", v)}
            label="Enabled"
          />
          <p className="text-muted text-xs">
            Fires for <span className="font-mono">{d.scope}</span> when {d.cond};
            checked every 30 seconds
            {r.type === "database_failover" ? ", once per event." : ", and notifies again when it resolves."}
          </p>
          {save.error && (
            <Alert>
              {save.error instanceof ApiError
                ? save.error.message
                : "Could not save the rule"}
            </Alert>
          )}
        </FormSection>
      </FormSections>
    </form>
  );
}
