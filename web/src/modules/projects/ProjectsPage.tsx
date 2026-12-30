import { useState, type FormEvent, type ReactNode } from "react";
import { Link, useNavigate } from "@tanstack/react-router";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { FolderKanban, Plus } from "lucide-react";
import { api, ApiError } from "@/lib/api";
import {
  useProjects,
  useServices,
  type Project,
  type Service,
  serviceState,
} from "@/lib/workloads";
import { PageHeader } from "@/ui/PageHeader";
import { Panel } from "@/ui/Panel";
import { EmptyState } from "@/ui/EmptyState";
import { Alert, Button, Field, Input, StatusBadge } from "@/ui/controls";
import { cn, gap, pad, stack } from "@/ui/cn";
import { TaskDots } from "@/entities/TaskDots";
import { UsageMatrix } from "@/entities/UsageMatrix";
import { NetRates, sumFigures, useUsage, type Figures } from "@/entities/usage";
import { formatBytes } from "./MetricsPanel";
import { useLazyList } from "@/ui/paging";
import { Combobox } from "@/ui/select";
import { ENV_NAMES } from "@/modules/suggest";

const nameRE = /^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$/;

/** All projects as cards: environments, services and their health. */
export function ProjectsPage() {
  const { data: projects = [], isLoading } = useProjects();
  const { data: services = [] } = useServices();
  const newTo: string = "/projects/new";
  const lazy = useLazyList(projects);
  const { data: usage } = useUsage();
  return (
    <div className={cn("flex flex-col", stack)}>
      <PageHeader
        crumbs={[]}
        title="Projects"
        actions={
          <Link to={newTo}>
            <Button variant="primary">
              <Plus className="size-3.5" /> New project
            </Button>
          </Link>
        }
      />
      {!isLoading && projects.length === 0 ? (
        <Panel>
          <EmptyState icon={FolderKanban} title="No projects yet">
            A project groups the services of one application. Each project has
            environments (production, staging, …) with their own services and
            shared variables.
          </EmptyState>
        </Panel>
      ) : (
        <div className={cn("flex flex-col", stack)}>
          <div className="flex flex-col">
            <div
              className={cn(
                "grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3",
                gap,
              )}
            >
              {lazy.shown.map((p) => (
                <ProjectCard
                  key={p.id}
                  project={p}
                  services={services.filter((s) => s.project === p.name)}
                  usage={
                    usage &&
                    sumFigures(usage.items.filter((u) => u.project === p.name))
                  }
                />
              ))}
            </div>
            {lazy.more}
          </div>
          <UsageMatrix />
        </div>
      )}
    </div>
  );
}

function ProjectCard({
  project: p,
  services,
  usage,
}: {
  project: Project;
  services: Service[];
  usage?: Figures;
}) {
  const to: string = `/projects/${p.name}`;
  const states = services.map(serviceState);
  const bad = states.filter((s) => s.tone === "bad").length;
  const running = services.reduce((n, s) => n + s.running, 0);
  const desired = services.reduce((n, s) => n + s.desiredCount, 0);
  return (
    <Link
      to={to}
      className={cn(
        "bg-surface border-line hover:border-line-strong flex flex-col gap-2 rounded-md border transition-colors",
        pad,
      )}
    >
      <div className="flex items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="truncate text-sm font-semibold">{p.name}</div>
          {p.description && (
            <div className="text-muted truncate text-xs">{p.description}</div>
          )}
        </div>
        {services.length > 0 && (
          <StatusBadge tone={bad ? "bad" : running < desired ? "info" : "ok"}>
            {bad
              ? `${bad} degraded`
              : running < desired
                ? "deploying"
                : "healthy"}
          </StatusBadge>
        )}
      </div>
      <div className="text-muted flex flex-wrap gap-x-3 font-mono text-xs">
        {p.environments.map((e) => (
          <span key={e}>{e}</span>
        ))}
      </div>
      <div className="text-muted flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
        <span>
          <span className="text-fg font-mono">{services.length}</span> service
          {services.length === 1 ? "" : "s"}
        </span>
        <span>
          <span className="text-fg font-mono">
            {running}/{desired}
          </span>{" "}
          tasks
        </span>
        {desired > 0 && (
          <TaskDots
            running={running}
            starting={services.reduce((n, s) => n + s.pending, 0)}
            desired={desired}
            max={16}
          />
        )}
      </div>
      {usage && (
        <dl className="border-line grid grid-cols-2 gap-x-3 gap-y-0.5 border-t pt-2 text-xs">
          <CardFigure label="CPU" value={`${usage.cpu.toFixed(2)} cores`} />
          <CardFigure label="Memory" value={formatBytes(usage.memoryBytes)} />
          <CardFigure label="Requests/s" value={usage.rps.toFixed(1)} />
          <CardFigure label="DB connections" value={usage.connections} />
          <CardFigure label="DB queries/s" value={usage.queriesPerSec.toFixed(1)} />
          <div className="col-span-2">
            <CardFigure
              label="Network"
              value={
                <NetRates
                  rx={usage.netInBytesPerSec}
                  tx={usage.netOutBytesPerSec}
                />
              }
            />
          </div>
        </dl>
      )}
    </Link>
  );
}

function CardFigure({ label, value }: { label: string; value: ReactNode }) {
  return (
    <div className="flex justify-between gap-2">
      <dt className="text-muted">{label}</dt>
      <dd className="text-fg font-mono tabular-nums">{value}</dd>
    </div>
  );
}

/** Full-page form for a new project and its first environment. */
export function NewProjectPage() {
  const qc = useQueryClient();
  const navigate = useNavigate();
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [env, setEnv] = useState("production");
  const create = useMutation({
    mutationFn: () =>
      api<Project>("POST", "/projects", {
        name,
        description,
        environment: env,
      }),
    onSuccess: (p) => {
      qc.invalidateQueries({ queryKey: ["projects"] });
      const to: string = `/projects/${p.name}`;
      void navigate({ to });
    },
  });
  const nameErr =
    name && !nameRE.test(name) ? "lowercase letters, digits and dashes" : "";
  const envErr =
    env && !nameRE.test(env) ? "lowercase letters, digits and dashes" : "";
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (name && !nameErr && !envErr) create.mutate();
  };
  return (
    <div className={cn("mx-auto flex w-full max-w-2xl flex-col", stack)}>
      <PageHeader crumbs={["Projects"]} title="New project" />
      <Panel>
        <form onSubmit={submit} className="flex flex-col gap-3">
          <Field
            label="Name"
            hint={
              nameErr ||
              "Used in URLs and internal DNS names, e.g. web.production.shop."
            }
          >
            <Input
              value={name}
              onChange={(e) => setName(e.target.value.toLowerCase())}
              placeholder="shop"
              className="font-mono"
              autoFocus
            />
          </Field>
          <Field label="Description (optional)">
            <Input
              value={description}
              onChange={(e) => setDescription(e.target.value)}
              placeholder="Storefront and its workers"
            />
          </Field>
          <Field
            label="First environment"
            hint={
              envErr || "Add more (staging, preview, …) from the project page."
            }
          >
            <Combobox
              suggestions={ENV_NAMES}
              value={env}
              onChange={(v) => setEnv(v.toLowerCase())}
              className="font-mono"
            />
          </Field>
          {create.error && (
            <Alert>
              {create.error instanceof ApiError
                ? create.error.message
                : "Could not create the project"}
            </Alert>
          )}
          <div className="flex justify-end gap-1.5">
            <Button
              type="button"
              variant="ghost"
              onClick={() => history.back()}
            >
              Cancel
            </Button>
            <Button
              type="submit"
              variant="primary"
              disabled={create.isPending || !name || !!nameErr || !!envErr}
            >
              {create.isPending ? "Creating…" : "Create project"}
            </Button>
          </div>
        </form>
      </Panel>
    </div>
  );
}
