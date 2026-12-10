import { useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { Globe, Trash2 } from "lucide-react";
import { api } from "@/lib/api";
import { useProjects } from "@/lib/workloads";
import { PageHeader } from "@/ui/PageHeader";
import { Panel } from "@/ui/Panel";
import { Tabs } from "@/ui/Tabs";
import { EmptyState } from "@/ui/EmptyState";
import { CopyBox } from "@/ui/CopyBox";
import { Alert, Button, Field, StatusBadge, Toggle } from "@/ui/controls";
import { ChipSelect, ChoiceCards } from "@/ui/choice";
import { Select } from "@/ui/select";
import { confirmAction } from "@/ui/dialogs";
import { cn, gap } from "@/ui/cn";
import { RecordsTab } from "./RecordsTab";
import { ChallengeTab } from "./ChallengeTab";
import { DomainSetup } from "./DomainSetup";
import {
  errText,
  invalidateAll,
  useAuthorities,
  useDomain,
  useProviders,
  type Domain,
} from "./lib";

type Tab = "Setup" | "Provider records" | "Challenge" | "Access";

function AccessTab({ d }: { d: Domain }) {
  const qc = useQueryClient();
  const navigate = useNavigate();
  const { data: projects = [] } = useProjects();
  const { data: providers = [] } = useProviders();
  const { data: authorities } = useAuthorities();
  const all = d.grants.some((g) => g.project === "*");
  const [access, setAccess] = useState<"all" | "chosen">(
    all ? "all" : "chosen",
  );
  const [chosen, setChosen] = useState<string[]>(
    d.grants.filter((g) => g.project !== "*").map((g) => g.project),
  );
  const [wildcards, setWildcards] = useState(
    d.grants.every((g) => g.wildcards),
  );
  const patch = useMutation({
    mutationFn: (body: Record<string, unknown>) =>
      api<Domain>("PUT", `/domains/${d.name}`, body),
    onSuccess: () => invalidateAll(qc),
  });
  const remove = useMutation({
    mutationFn: (force: boolean) =>
      api("DELETE", `/domains/${d.name}${force ? "?force=true" : ""}`),
    onSuccess: () => {
      invalidateAll(qc);
      void navigate({ to: "/domains" as string });
    },
  });
  const current = d.grants
    .filter((g) => g.project !== "*")
    .map((g) => g.project);
  const dirty =
    access === "all"
      ? !all
      : all ||
        chosen.length !== current.length ||
        !chosen.every((p) => current.includes(p)) ||
        wildcards !== d.grants.every((g) => g.wildcards);
  return (
    <div className={cn("grid grid-cols-1 lg:grid-cols-2", gap)}>
      <Panel title="Who may use it">
        <div className="flex flex-col gap-3">
          <ChoiceCards
            label="Who may use it"
            value={access}
            onChange={setAccess}
            options={[
              {
                value: "all",
                title: "All projects",
                description:
                  "Any service may take this domain, a subdomain or a wildcard under it.",
              },
              {
                value: "chosen",
                title: "Chosen projects",
                description: "Only the projects you pick.",
              },
            ]}
          />
          {access === "chosen" && (
            <>
              <ChipSelect
                label="Projects"
                value={chosen}
                onChange={setChosen}
                options={projects.map((p) => ({
                  value: p.name,
                  label: p.name,
                }))}
                mono
                empty="No projects yet."
              />
              <Toggle
                checked={wildcards}
                onChange={setWildcards}
                label="They may use wildcard hosts"
              />
            </>
          )}
          {patch.error && (
            <Alert>{errText(patch.error, "Could not save")}</Alert>
          )}
          <div>
            <Button
              variant="primary"
              disabled={
                patch.isPending ||
                (access === "chosen" && chosen.length === 0) ||
                !dirty
              }
              onClick={() =>
                patch.mutate({
                  grants:
                    access === "all"
                      ? [{ project: "*", wildcards: true }]
                      : chosen.map((p) => ({ project: p, wildcards })),
                })
              }
            >
              Save access
            </Button>
          </div>
          <p className="text-faint text-xs">
            Services that already use a name keep working; this decides who may
            add names. The platform's own names (the base domain, registry.,
            git., agent., db.) are never available.
          </p>
        </div>
      </Panel>
      <div className="flex flex-col gap-2">
        <Panel title="DNS provider">
          <div className="flex flex-col gap-2">
            <Field
              label="Provider"
              hint={
                d.mode === "managed"
                  ? "SynCloud writes this domain's records through it."
                  : "No provider: records are shown for you to create."
              }
            >
              <Select
                value={d.providerId ?? ""}
                onChange={(v) => patch.mutate({ provider: v })}
              >
                <option value="">None (manual)</option>
                {providers.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name}
                  </option>
                ))}
              </Select>
            </Field>
          </div>
        </Panel>
        <Panel title="Certificates">
          <div className="flex flex-col gap-2">
            <Toggle
              checked={d.wildcardPolicy === "on"}
              onChange={(v) =>
                patch.mutate({ wildcardPolicy: v ? "on" : "off" })
              }
              label={`Keep one wildcard certificate for ${d.name} and *.${d.name}`}
              hint={
                d.mode === "managed"
                  ? "Issued and renewed by itself with DNS-01."
                  : "Manual domain: its TXT record must be added at each renewal."
              }
            />
            <Field label="Certificate authority for this domain">
              <Select
                value={d.authorityId ?? ""}
                onChange={(v) => patch.mutate({ authority: v })}
              >
                <option value="">The cluster's default</option>
                {(authorities?.items ?? [])
                  .filter((a) => a.kind === "acme")
                  .map((a) => (
                    <option key={a.id} value={a.id}>
                      {a.name}
                    </option>
                  ))}
              </Select>
            </Field>
          </div>
        </Panel>
        <Panel title="Remove">
          <div className="flex items-center justify-between gap-2">
            <p className="text-muted text-xs">
              Stops managing {d.name}. Nothing is deleted at the provider, and
              services and certificates keep working.
            </p>
            <Button
              variant="danger"
              onClick={async () => {
                const use = d.use.services + d.use.certificates;
                if (
                  !(await confirmAction(
                    `Remove ${d.name}? ${use > 0 ? `${d.use.services} service domain(s) and ${d.use.certificates} certificate(s) use it; they keep working.` : "Nothing uses it."}`,
                  ))
                )
                  return;
                remove.mutate(use > 0);
              }}
            >
              <Trash2 className="size-3.5" /> Remove domain
            </Button>
          </div>
          {remove.error && (
            <Alert>
              {errText(remove.error, "Could not remove the domain")}
            </Alert>
          )}
        </Panel>
      </div>
    </div>
  );
}

export function DomainPage() {
  const { zone } = useParams({ strict: false }) as { zone: string };
  const { data: d, error, isLoading } = useDomain(zone);
  const [tab, setTab] = useState<Tab>("Setup");
  if (isLoading) return <p className="text-muted text-xs">Loading…</p>;
  if (error || !d) {
    return (
      <EmptyState icon={Globe} title="No such domain">
        {errText(error, `${zone} is not registered.`)}{" "}
        <Link to={"/domains" as string} className="underline">
          Back to domains
        </Link>
      </EmptyState>
    );
  }
  return (
    <div className={cn("flex flex-col", gap)}>
      <PageHeader
        crumbs={[
          <Link key="d" to={"/domains" as string}>
            Domains
          </Link>,
        ]}
        title={<span className="font-mono">{d.name}</span>}
        status={
          d.mode === "managed" ? (
            <StatusBadge tone="ok">{d.provider ?? "provider"}</StatusBadge>
          ) : (
            <StatusBadge tone="neutral">manual DNS</StatusBadge>
          )
        }
      />
      <Tabs
        tabs={
          d.mode === "managed"
            ? ["Setup", "Provider records", "Challenge", "Access"]
            : ["Setup", "Challenge", "Access"]
        }
        value={tab}
        onChange={(t) => setTab(t as Tab)}
      />
      {tab === "Setup" && (
        <DomainSetup
          d={d}
          onRecords={
            d.mode === "managed" ? () => setTab("Provider records") : undefined
          }
        />
      )}
      {d.mode === "managed" && d.nameServers && d.nameServers.length > 0 && tab === "Setup" && (
        <Panel title="Name servers to set at your registrar">
          <div className="flex flex-col gap-1.5">
            {d.nameServers.map((ns) => (
              <CopyBox key={ns} value={ns} />
            ))}
          </div>
        </Panel>
      )}
      {tab === "Provider records" && <RecordsTab domain={d} />}
      {tab === "Challenge" && <ChallengeTab d={d} />}
      {tab === "Access" && <AccessTab d={d} />}
    </div>
  );
}
