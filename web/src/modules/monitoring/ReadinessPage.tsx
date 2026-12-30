import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ArrowRight, ShieldCheck } from "lucide-react";
import { api, ApiError } from "@/lib/api";
import { PageHeader } from "@/ui/PageHeader";
import { Panel } from "@/ui/Panel";
import { EmptyState } from "@/ui/EmptyState";
import { Alert, Button, StatusBadge } from "@/ui/controls";
import { confirmAction } from "@/ui/dialogs";
import { cn, stack } from "@/ui/cn";

export interface Finding {
  key: string;
  severity: "outage" | "degraded" | "advice";
  title: string;
  why: string;
  fix: string;
  link: string;
  project?: string;
  accepted?: boolean;
}

const groups = [
  {
    severity: "outage",
    title: "Would cause an outage",
    note: "One server or one link failing takes something down, or loses data.",
    tone: "bad",
  },
  {
    severity: "degraded",
    title: "Would make things worse",
    note: "The platform goes on, with something missing.",
    tone: "warn",
  },
  {
    severity: "advice",
    title: "Advice",
    note: "Worth doing; nothing is at risk today because of it.",
    tone: "info",
  },
] as const;

/** Weak points, before one of them fails (Phase 30h). */
export function ReadinessPage() {
  const q = useQuery({
    queryKey: ["readiness"],
    queryFn: () => api<{ findings: Finding[] }>("GET", "/readiness"),
    refetchInterval: 60_000,
  });
  const findings = q.data?.findings ?? [];
  const client = useQueryClient();
  const change = useMutation({
    mutationFn: ({ key, accept }: { key: string; accept: boolean }) =>
      accept
        ? api("PUT", "/readiness/accepted", { key })
        : api("DELETE", `/readiness/accepted?key=${encodeURIComponent(key)}`),
    onSuccess: () => client.invalidateQueries({ queryKey: ["readiness"] }),
  });
  const accept = async (f: Finding) => {
    if (
      await confirmAction(
        `Accept this risk? "${f.title}" stays listed as accepted and raises no alert unless it gets worse.`,
      )
    )
      change.mutate({ key: f.key, accept: true });
  };
  const row = (f: Finding) => (
    <li
      key={f.key}
      className="flex flex-col gap-1.5 py-2.5 first:pt-0 last:pb-0 sm:flex-row sm:items-start sm:justify-between sm:gap-3"
    >
      <div className="flex min-w-0 flex-col gap-0.5">
        <span className="font-medium break-words">{f.title}</span>
        <span className="text-muted">{f.why}</span>
        <span>{f.fix}</span>
      </div>
      <div className="flex shrink-0 items-center gap-3">
        <Button
          variant="ghost"
          disabled={change.isPending}
          onClick={() =>
            f.accepted
              ? change.mutate({ key: f.key, accept: false })
              : void accept(f)
          }
        >
          {f.accepted ? "Stop accepting" : "Accept this risk"}
        </Button>
        <Link
          to={f.link as string}
          className="text-muted hover:text-fg inline-flex items-center gap-1"
        >
          Open <ArrowRight className="size-3.5" />
        </Link>
      </div>
    </li>
  );
  const accepted = findings.filter((f) => f.accepted);
  return (
    <div className={cn("flex flex-col", stack)}>
      <div className="flex flex-col gap-1">
        <PageHeader crumbs={["Monitoring"]} title="Readiness" />
        <p className="text-muted text-xs">
          What would fail badly, so that you can fix it before it does.
        </p>
      </div>
      {q.error && (
        <Alert>
          {q.error instanceof ApiError
            ? q.error.message
            : "Could not check the cluster"}
        </Alert>
      )}
      {change.error && (
        <Alert>
          {change.error instanceof ApiError
            ? change.error.message
            : "Could not change it"}
        </Alert>
      )}
      {q.data && findings.length === 0 && (
        <Panel>
          <EmptyState icon={ShieldCheck} title="Nothing found">
            No single failure of a server takes down anything you can see.
          </EmptyState>
        </Panel>
      )}
      {groups.map((g) => {
        const list = findings.filter(
          (f) => f.severity === g.severity && !f.accepted,
        );
        if (list.length === 0) return null;
        return (
          <Panel
            key={g.severity}
            title={g.title}
            description={g.note}
            actions={<StatusBadge tone={g.tone}>{list.length}</StatusBadge>}
          >
            <ul className="divide-line flex flex-col divide-y text-xs">
              {list.map(row)}
            </ul>
          </Panel>
        );
      })}
      {accepted.length > 0 && (
        <Panel
          title="Accepted"
          description="Left as they are on purpose. They raise no alert unless they get worse."
          actions={<StatusBadge tone="info">{accepted.length}</StatusBadge>}
        >
          <ul className="divide-line flex flex-col divide-y text-xs">
            {accepted.map(row)}
          </ul>
        </Panel>
      )}
    </div>
  );
}
