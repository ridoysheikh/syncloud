import { useRegions } from "@/lib/nodes";
import { useEffect, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Boxes, Layers, Plus } from "lucide-react";
import { Select } from "@/ui/select";
import { api, ApiError } from "@/lib/api";
import {
  envPath,
  useProjects,
  useServices,
  useSharedVars,
  type Service,
} from "@/lib/workloads";
import { ServiceCard } from "@/entities/services";
import { PageHeader } from "@/ui/PageHeader";
import { FormSection, FormSections, Panel } from "@/ui/Panel";
import { EmptyState } from "@/ui/EmptyState";
import { Alert, Button, Field, Input } from "@/ui/controls";
import { cn, gap, stack } from "@/ui/cn";
import { useLazyList } from "@/ui/paging";
import { formatBytes, MetricsPanel } from "./MetricsPanel";
import { fmtRate, sumFigures, useUsage } from "@/entities/usage";
import { fmtMs, fmtRps } from "@/modules/traffic/Traffic";
import { StatTile } from "@/ui/StatTile";
import { LogsView } from "@/modules/logs/LogsView";
import { RequestsTail, TrafficPanel } from "@/modules/traffic/Traffic";
import {
  toRows,
  toVars,
  VarsEditor,
  varsError,
  type VarRow,
} from "./VarsEditor";
import { Tabs } from "@/ui/Tabs";
import { ProjectNodesPanel } from "./NodeLimits";
import { LoadBalancerTab } from "./ProjectProtection";
import { DatabasesTable } from "@/modules/databases/DatabasesPage";
import { useDatabases } from "@/lib/databases";
import { ProjectDeployments } from "@/modules/compute/Deployments";
import { ProjectDomains } from "./ProjectDomains";
import {
  DangerZone,
  DeployLockBanner,
  EnvironmentsPanel,
} from "./ProjectSettings";
import { ErrorBoundary } from "@/ui/ErrorBoundary";

type Tab =
  | "services"
  | "databases"
  | "deployments"
  | "domains"
  | "load-balancer"
  | "metrics"
  | "traffic"
  | "logs"
  | "variables"
  | "settings";

const MANAGE = "\u0000manage";

/** The project's environment, switched in place (keeps the open tab). */
function EnvironmentSelect({
  environments,
  value,
  counts,
  onChange,
  onManage,
}: {
  environments: string[];
  value: string;
  counts: Record<string, number>;
  onChange: (env: string) => void;
  onManage: () => void;
}) {
  return (
    <div className="flex items-center gap-1.5">
      <span className="text-muted flex items-center gap-1 text-xs">
        <Layers className="size-3.5 shrink-0" aria-hidden />
        Environment
      </span>
      <Select
        size="sm"
        aria-label="Environment"
        value={value}
        onChange={(v) => (v === MANAGE ? onManage() : v !== value && onChange(v))}
        className="min-w-36"
        options={[
          ...environments.map((e) => {
            const n = counts[e] ?? 0;
            return { value: e, label: e, hint: `${n} ${n === 1 ? "service" : "services"}` };
          }),
          { value: MANAGE, label: "Manage environments…", text: "manage environments" },
        ]}
      />
    </div>
  );
}

/** One project: its environments, their services and shared variables. */
export function ProjectPage() {
  const params = useParams({ strict: false }) as {
    project: string;
    env?: string;
  };
  const navigate = useNavigate();
  const { data: projects, isLoading } = useProjects();
  const { data: services = [] } = useServices();
  // ?tab=settings (links from elsewhere) opens that tab.
  const [tab, setTab] = useState<Tab>(
    () =>
      (new URLSearchParams(window.location.search).get("tab") as Tab | null) ??
      "services",
  );
  const p = projects?.find((x) => x.name === params.project);
  if (!p) {
    return isLoading ? null : (
      <Alert tone="warn">Project {params.project} not found.</Alert>
    );
  }
  const env =
    params.env && p.environments.includes(params.env)
      ? params.env
      : (p.environments[0] ?? "production");
  const inEnv = services.filter(
    (s) => s.project === p.name && s.environment === env,
  );
  const newTo: string = `/projects/${p.name}/${env}/new-service`;
  const counts: Record<string, number> = {};
  for (const s of services) {
    if (s.project === p.name) counts[s.environment] = (counts[s.environment] ?? 0) + 1;
  }

  return (
    <div className={cn("flex flex-col", stack)}>
      <div className="flex flex-col gap-2">
        <PageHeader
          crumbs={[
            <Link key="p" to={"/projects" as string} className="hover:text-fg">
              Projects
            </Link>,
          ]}
          title={p.name}
          actions={
            <>
              <EnvironmentSelect
                environments={p.environments}
                value={env}
                counts={counts}
                onChange={(e) => void navigate({ to: `/projects/${p.name}/${e}` as string })}
                onManage={() => setTab("settings")}
              />
              <Link to={newTo}>
                <Button variant="primary">
                  <Plus className="size-3.5" /> New service
                </Button>
              </Link>
            </>
          }
        />
        {p.description && <p className="text-muted text-xs">{p.description}</p>}
        <DeployLockBanner project={p.name} env={env} />
      </div>
      <ProjectFigures project={p.name} env={env} />
      <div className="flex min-w-0 flex-col gap-1.5 sm:gap-2 md:gap-3 lg:gap-4">
        <div className="flex flex-wrap-reverse items-end justify-between gap-x-2 gap-y-1">
          <Tabs
            className="flex-1"
            tabs={
              [
                "services",
                "databases",
                "deployments",
                "domains",
                "load-balancer",
                "metrics",
                "traffic",
                "logs",
                "variables",
                "settings",
              ] as Tab[]
            }
            value={tab}
            onChange={setTab}
            label={(t) =>
              t === "variables" ? "Shared variables" : t === "load-balancer" ? "Load balancer" : t
            }
          />
        </div>
        <ErrorBoundary resetKey={tab}>
          {tab === "services" && <ServiceGrid services={inEnv} newTo={newTo} />}
          {tab === "databases" && <ProjectDatabases project={p.name} env={env} />}
          {tab === "deployments" && (
            <ProjectDeployments
              key={env}
              project={p.name}
              env={env}
              services={inEnv.map((s) => s.name)}
            />
          )}
          {tab === "domains" && (
            <ProjectDomains key={env} project={p.name} env={env} services={inEnv} />
          )}
          {tab === "load-balancer" && (
            <LoadBalancerTab key={p.name} project={p.name} environments={p.environments} />
          )}
          {tab === "metrics" && (
            <MetricsPanel key={env} path={envPath(p.name, env)} by="service" />
          )}
          {tab === "traffic" && (
            <div className={cn("flex flex-col", stack)}>
              <TrafficPanel
                key={env}
                path={`${envPath(p.name, env)}/traffic`}
                scope="environment"
              />
              <RequestsTail filter={{ project: p.name, environment: env }} />
            </div>
          )}
          {tab === "logs" && (
            <LogsView key={env} filter={{ project: p.name, environment: env }} />
          )}
          {tab === "variables" && (
            <SharedVariables
              key={env}
              project={p.name}
              env={env}
              services={inEnv}
            />
          )}
          {tab === "settings" && (
            <ProjectSettings
              key={p.name}
              project={p.name}
              projectId={p.id}
              createdAt={p.createdAt}
              description={p.description}
              rollbackWindow={p.rollbackWindow}
              homeRegion={p.homeRegion}
              nodes={p.nodes ?? []}
              services={services.filter((s) => s.project === p.name)}
            />
          )}
        </ErrorBoundary>
      </div>
    </div>
  );
}

function ServiceGrid({
  services,
  newTo,
}: {
  services: Service[];
  newTo: string;
}) {
  const lazy = useLazyList(services);
  if (services.length === 0) {
    return (
      <Panel>
        <EmptyState icon={Boxes} title="No services in this environment">
          <Link to={newTo} className="text-accent">
            Create a service
          </Link>{" "}
          from a container image or a Git repository.
        </EmptyState>
      </Panel>
    );
  }
  return (
    <div className="flex flex-col">
      <div
        className={cn(
          "grid grid-cols-1 sm:grid-cols-2 xl:grid-cols-3 2xl:grid-cols-4",
          gap,
        )}
      >
        {lazy.shown.map((s) => (
          <ServiceCard key={s.id} service={s} />
        ))}
      </div>
      {lazy.more}
    </div>
  );
}

function SharedVariables({
  project,
  env,
  services,
}: {
  project: string;
  env: string;
  services: Service[];
}) {
  const qc = useQueryClient();
  const { data, isLoading } = useSharedVars(project, env);
  const [rows, setRows] = useState<VarRow[]>([]);
  const [result, setResult] = useState<string[] | null>(null);
  useEffect(() => {
    if (data) setRows(toRows(data));
  }, [data]);
  const save = useMutation({
    mutationFn: () =>
      api<{ variables: Record<string, string>; redeployed: string[] }>(
        "PUT",
        `${envPath(project, env)}/variables`,
        {
          variables: toVars(rows),
        },
      ),
    onSuccess: (r) => {
      setResult(r.redeployed);
      qc.setQueryData(["shared-vars", project, env], r.variables);
      qc.invalidateQueries({ queryKey: ["services"] });
    },
  });
  const err = varsError(rows);
  const dirty =
    JSON.stringify(toVars(rows)) !== JSON.stringify(toVars(toRows(data)));
  if (isLoading) return null;
  return (
    <Panel
      title={`Shared variables · ${env}`}
      actions={
        <Button
          variant="primary"
          disabled={!dirty || !!err || save.isPending}
          onClick={() => save.mutate()}
        >
          {save.isPending
            ? "Saving…"
            : services.length
              ? "Save and redeploy"
              : "Save"}
        </Button>
      }
    >
      <div className="flex flex-col gap-2">
        <p className="text-muted text-xs">
          Every service in <span className="text-fg">{env}</span> gets these
          variables. A service's own variable with the same name wins. Saving
          rolls the affected services out as a new revision, one task at a time.
        </p>
        <VarsEditor
          rows={rows}
          onChange={(r) => (setRows(r), setResult(null))}
        />
        {err && <Alert>{err}</Alert>}
        {save.error && (
          <Alert>
            {save.error instanceof ApiError
              ? save.error.message
              : "Could not save"}
          </Alert>
        )}
        {result && (
          <Alert tone="info">
            Saved.{" "}
            {result.length
              ? `Redeploying ${result.join(", ")}.`
              : "No service needed a redeploy."}
          </Alert>
        )}
      </div>
    </Panel>
  );
}

function ProjectSettings({
  project,
  projectId,
  createdAt,
  description,
  rollbackWindow,
  homeRegion,
  nodes,
  services,
}: {
  project: string;
  projectId: string;
  createdAt: string;
  description: string;
  rollbackWindow: number;
  homeRegion: string;
  nodes: string[];
  services: Service[];
}) {
  return (
    <FormSections>
      <ProjectGeneralPanel
        project={project}
        projectId={projectId}
        createdAt={createdAt}
        description={description}
        rollbackWindow={rollbackWindow}
        homeRegion={homeRegion}
      />
      <EnvironmentsPanel project={project} services={services} />
      <ProjectNodesPanel project={project} nodes={nodes} services={services} />
      <DangerZone project={project} services={services} />
    </FormSections>
  );
}

/** What the environment's services and databases use right now. */
function ProjectFigures({ project, env }: { project: string; env: string }) {
  const { data } = useUsage();
  if (!data) return null;
  const mine = data.items.filter(
    (u) => u.project === project && u.environment === env,
  );
  if (mine.length === 0) return null;
  const f = sumFigures(mine);
  return (
    <div className={cn("grid grid-cols-2 sm:grid-cols-4 xl:grid-cols-7", gap)}>
      <StatTile
        label="CPU"
        value={f.cpu.toFixed(2)}
        unit="cores"
        hint={`${f.tasks}/${f.desired} tasks`}
      />
      <StatTile label="Memory" value={formatBytes(f.memoryBytes)} />
      <StatTile
        label="Requests"
        value={data.traffic ? fmtRps(f.rps) : "—"}
        hint={
          data.traffic
            ? `${fmtRps(f.errors5xx)} 5xx · p95 ${fmtMs(f.p95Ms)}`
            : "needs request metrics"
        }
        tone={f.errors5xx > 0 ? "bad" : undefined}
      />
      <StatTile
        label="Network in"
        value={fmtRate(f.netInBytesPerSec)}
        hint={`out ${fmtRate(f.netOutBytesPerSec)}`}
      />
      <StatTile
        label="Disk read"
        value={fmtRate(f.diskReadBytesPerSec)}
        hint={`write ${fmtRate(f.diskWriteBytesPerSec)}`}
      />
      <StatTile label="DB connections" value={f.connections} hint="open now" />
      <StatTile label="DB queries" value={f.queriesPerSec.toFixed(1)} unit="/s" />
    </div>
  );
}

function ProjectDatabases({ project, env }: { project: string; env: string }) {
  const { data = [], isLoading } = useDatabases();
  const items = data.filter(
    (d) => d.project === project && d.environment === env,
  );
  // Databases elsewhere (standalone or other projects) this environment may
  // connect to through their access lists.
  const reachable = data.filter(
    (d) =>
      !(d.project === project && d.environment === env) &&
      d.network.access.some(
        (a) =>
          a === `project:${project}` ||
          a === `environment:${project}/${env}` ||
          a.startsWith(`service:${project}/${env}/`),
      ),
  );
  const newTo: string = `/projects/${project}/${env}/new-database`;
  return (
    <div className={cn("flex flex-col", stack)}>
      <Panel
        title={`Databases in ${env} (${items.length})`}
        actions={
          <Link to={newTo}>
            <Button variant="primary">
              <Plus className="size-3.5" /> New database
            </Button>
          </Link>
        }
      >
        <DatabasesTable items={items} loading={isLoading} showProject={false} />
      </Panel>
      {reachable.length > 0 && (
        <Panel
          title={`Other databases ${env} can reach (${reachable.length})`}
        >
          <DatabasesTable items={reachable} />
        </Panel>
      )}
    </div>
  );
}

/** A project's description and how many revisions stay rollback-ready. */
function ProjectGeneralPanel({
  project,
  projectId,
  createdAt,
  description,
  rollbackWindow,
  homeRegion,
}: {
  project: string;
  projectId: string;
  createdAt: string;
  description: string;
  rollbackWindow: number;
  homeRegion: string;
}) {
  const qc = useQueryClient();
  const [home, setHome] = useState(homeRegion);
  const regions = useRegions([homeRegion]);
  const [desc, setDesc] = useState(description);
  const [win, setWin] = useState(String(rollbackWindow));
  const save = useMutation({
    mutationFn: () =>
      api("PUT", `/projects/${project}`, {
        description: desc,
        rollbackWindow: Number(win),
        homeRegion: home,
      }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["projects"] }),
  });
  const n = Number(win);
  const bad = !Number.isInteger(n) || n < 1 || n > 50;
  const dirty = desc !== description || n !== rollbackWindow || home !== homeRegion;
  return (
    <FormSection
      title="General"
      description="What the project runs, and how far back its services can roll back."
    >
      <div
        className={cn(
          "grid grid-cols-1 items-start sm:grid-cols-[minmax(0,2fr)_minmax(0,1fr)]",
          gap,
        )}
      >
        <Field label="Description">
          <Input
            value={desc}
            maxLength={500}
            onChange={(e) => setDesc(e.target.value)}
            placeholder="What this project runs"
          />
        </Field>
        <Field
          label="Rollback window"
          hint="The latest revisions of each service whose images registry cleanup keeps, so you can roll back to them (1–50)."
        >
          <Input
            type="number"
            min={1}
            max={50}
            presets={[3, 5, 10, 20]} value={win}
            onChange={(e) => setWin(e.target.value)}
            aria-invalid={bad}
          />
        </Field>
        {regions.length > 0 && (
          <Field
            label="Home region"
            hint="Services run here, spread over its zones, and move back when it recovers."
          >
            <Select value={home} onChange={setHome} className="w-full">
              <option value="">no preference</option>
              {regions.map((r) => (
                <option key={r} value={r}>
                  {r}
                </option>
              ))}
            </Select>
          </Field>
        )}
      </div>
      <dl className="text-muted flex flex-wrap gap-x-4 gap-y-1 text-xs">
        <div>
          <dt className="inline">ID </dt>
          <dd className="text-fg inline font-mono break-all">{projectId}</dd>
        </div>
        <div>
          <dt className="inline">Created </dt>
          <dd className="text-fg inline">
            {new Date(createdAt).toLocaleDateString()}
          </dd>
        </div>
      </dl>
      {save.error && (
        <Alert>
          {save.error instanceof ApiError
            ? save.error.message
            : "Could not save the project"}
        </Alert>
      )}
      <div>
        <Button
          variant="primary"
          disabled={!dirty || bad || save.isPending}
          onClick={() => save.mutate()}
        >
          {save.isPending ? "Saving…" : "Save"}
        </Button>
      </div>
    </FormSection>
  );
}
