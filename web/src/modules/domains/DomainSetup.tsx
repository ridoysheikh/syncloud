import { useQueries, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Check, Cloud, Copy, Globe, Plus, Upload } from "lucide-react";
import { useState } from "react";
import { api } from "@/lib/api";
import { Panel } from "@/ui/Panel";
import { DataTable } from "@/ui/DataTable";
import { EmptyState } from "@/ui/EmptyState";
import { Alert, Button, IconButton, StatusBadge } from "@/ui/controls";
import { cn, stack } from "@/ui/cn";
import { CertStatus } from "./CertBits";
import { CertTable } from "./CertTable";
import {
  useCertificates,
  useChallenge,
  type Certificate,
  type Domain,
} from "./lib";
import { globalDNSQuery } from "./globaldns";

/* One domain at a glance: the DNS records it needs, every name in use across
   projects, and its certificates. */

interface Name {
  host: string;
  kind: "platform" | "custom" | "generated" | "database";
  project?: string;
  environment?: string;
  name?: string;
  path?: string;
  redirectTo?: string;
  targets: string[];
}

interface Check {
  ready: boolean;
  partial: boolean;
  missing: string[];
  addresses: string[];
}

interface Need {
  type: "A" | "CNAME" | "TXT";
  name: string;
  value: string;
  why: string;
  /** Known without a DNS lookup (challenge records). */
  present?: boolean;
  project?: string;
}

const checkQuery = (host: string, project = "") => ({
  queryKey: ["dm", "reach", host, project],
  queryFn: () =>
    api<Check>(
      "GET",
      `/domains/check?host=${encodeURIComponent(host)}&project=${encodeURIComponent(project)}`,
    ),
  refetchInterval: 30_000,
});

function DnsStatus({ check }: { check?: Check }) {
  if (!check) return <span className="text-faint">checking…</span>;
  if (check.ready) return <StatusBadge tone="ok">correct</StatusBadge>;
  if (check.addresses.length === 0)
    return <StatusBadge tone="warn">missing</StatusBadge>;
  return (
    <span title={`resolves to ${check.addresses.join(", ")}`}>
      <StatusBadge tone="warn">
        {check.partial ? "incomplete" : "points elsewhere"}
      </StatusBadge>
    </span>
  );
}

function Copyable({ value }: { value: string }) {
  const [done, setDone] = useState(false);
  return (
    <span className="flex max-w-xs min-w-0 items-center gap-1">
      <span className="truncate font-mono" title={value}>
        {value}
      </span>
      <IconButton
        label="Copy"
        onClick={() =>
          navigator.clipboard?.writeText(value).then(() => {
            setDone(true);
            setTimeout(() => setDone(false), 1500);
          })
        }
      >
        {done ? (
          <Check className="text-ok size-3.5" />
        ) : (
          <Copy className="size-3.5" />
        )}
      </IconButton>
    </span>
  );
}

/** The certificate that serves host, wildcards included. */
function coveringCert(certs: Certificate[], host: string) {
  const wildcard = "*." + host.split(".").slice(1).join(".");
  const covering = certs.filter(
    (c) =>
      c.status !== "revoked" &&
      (c.names.includes(host) || c.names.includes(wildcard)),
  );
  return covering.find((c) => c.status === "valid") ?? covering[0];
}

function owner(n: Name) {
  if (n.kind === "platform")
    return <span className="text-muted">SynCloud: {n.name}</span>;
  const to =
    n.kind === "database"
      ? `/databases/${n.name}`
      : `/projects/${n.project}/${n.environment}/services/${n.name}`;
  return (
    <Link to={to as string} className="hover:text-accent">
      {n.project ? `${n.project} / ${n.environment} / ` : ""}
      {n.name}
    </Link>
  );
}

export function DomainSetup({
  d,
  onRecords,
}: {
  d: Domain;
  /** Opens the provider's records (managed domains). */
  onRecords?: () => void;
}) {
  const names = useQuery({
    queryKey: ["dm", "names", d.name],
    queryFn: () =>
      api<{ items: Name[]; shared: string[] }>(
        "GET",
        `/domains/${encodeURIComponent(d.name)}/names`,
      ),
    refetchInterval: 30_000,
  });
  const { data: certs = [] } = useCertificates();
  const { data: global } = useQuery({ ...globalDNSQuery, retry: false });
  const { data: route } = useChallenge(d.name, "");
  const items = names.data?.items ?? [];
  const shared = names.data?.shared ?? [];
  const zoneCerts = certs.filter(
    (c) => c.zone === d.name && c.status !== "revoked",
  );

  const needs: Need[] = [];
  for (const ip of shared) {
    needs.push({
      type: "A",
      name: d.name,
      value: ip,
      why: "the domain itself",
    });
    needs.push({
      type: "A",
      name: `*.${d.name}`,
      value: ip,
      why: "every subdomain at once, now and later",
    });
  }
  // Names served somewhere else (a project's own load balancer) need their own.
  const seen = new Set<string>();
  for (const n of items) {
    if (n.host === d.name || seen.has(n.host)) continue;
    seen.add(n.host);
    if (n.targets.join() === shared.join()) continue;
    for (const ip of n.targets)
      needs.push({
        type: "A",
        name: n.host,
        value: ip,
        why: `project ${n.project} has its own load balancer`,
        project: n.project,
      });
  }
  if (route?.cname)
    needs.push({
      type: "CNAME",
      name: route.cname.name,
      value: route.cname.target,
      why: "lets certificates (wildcards too) be issued and renewed",
      present: route.cname.present,
    });
  for (const c of zoneCerts)
    for (const ch of c.order?.challenges ?? [])
      if (ch.mode === "manual")
        needs.push({
          type: "TXT",
          name: ch.name,
          value: ch.value,
          why: `pending certificate for ${c.names[0]}`,
          present: ch.present,
        });

  const aNeeds = needs.filter((n) => n.type === "A");
  const checkKeys = [
    ...new Map(
      [
        ...aNeeds.map((n) => [n.name, n.project ?? ""] as const),
        ...items.map((n) => [n.host, n.project ?? ""] as const),
      ].map(([h, p]) => [h, p]),
    ),
  ];
  const checks = useQueries({
    queries: checkKeys.map(([h, p]) => checkQuery(h, p)),
  });
  const checkOf = (host: string) =>
    checks[checkKeys.findIndex(([h]) => h === host)]?.data;

  return (
    <div className={cn("flex flex-col", stack)}>
      {d.mode !== "managed" && shared.length > 1 && (
        <Alert tone="warn">
          This domain cannot switch by itself: if a load balancer stops
          answering, visitors are still sent to it. Connect a DNS provider for{" "}
          {d.name} on the Access tab, then point its names at the cluster with
          “Keep it following the load balancers”. Or{" "}
          <Link to={"/domains/global-dns" as string} className="underline">
            use global DNS
          </Link>
          {global?.zone ? (
            <>
              : point a CNAME at{" "}
              <span className="font-mono">{global.zone}</span>.
            </>
          ) : (
            "."
          )}
        </Alert>
      )}
      <Panel
        title="1. DNS records you need"
        actions={
          onRecords && (
            <Button onClick={onRecords}>
              <Cloud className="size-3.5" /> Create them at the provider
            </Button>
          )
        }
      >
        <DataTable
          rows={needs}
          rowKey={(n) => `${n.type}/${n.name}/${n.value}`}
          empty={
            <p className="text-muted py-3 text-xs">
              {names.isLoading ? "Loading…" : "The cluster's public IP is unknown."}
            </p>
          }
          columns={[
            { header: "Type", cell: (n) => n.type },
            { header: "Name", cell: (n) => <Copyable value={n.name} /> },
            { header: "Value", cell: (n) => <Copyable value={n.value} /> },
            {
              header: "Status",
              cell: (n) =>
                n.type === "A" ? (
                  <DnsStatus check={checkOf(n.name)} />
                ) : n.present ? (
                  <StatusBadge tone="ok">correct</StatusBadge>
                ) : (
                  <StatusBadge tone="warn">missing</StatusBadge>
                ),
            },
            {
              header: "Why",
              cell: (n) => <span className="text-muted">{n.why}</span>,
            },
          ]}
        />
      </Panel>
      <Panel title="2. Names in use">
        <DataTable
          rows={items}
          rowKey={(n) => n.host + (n.path ?? "")}
          empty={
            <EmptyState icon={Globe} title="Nothing uses this domain yet">
              Give a service a name under it on the service's Networking tab.
            </EmptyState>
          }
          columns={[
            {
              header: "Name",
              cell: (n) => (
                <span className="font-mono break-all">
                  {n.host}
                  {n.path}
                  {n.redirectTo && (
                    <span className="text-faint"> → {n.redirectTo}</span>
                  )}
                </span>
              ),
            },
            { header: "Used by", cell: owner },
            { header: "DNS", cell: (n) => <DnsStatus check={checkOf(n.host)} /> },
            {
              header: "SSL",
              cell: (n) => {
                const c = coveringCert(certs, n.host);
                return c ? (
                  <Link to={`/domains/certificates/${c.id}` as string}>
                    <CertStatus c={c} />
                  </Link>
                ) : (
                  <Link
                    to={`/domains/certificates/new?domain=${d.name}` as string}
                    className="text-warn underline"
                  >
                    request
                  </Link>
                );
              },
            },
          ]}
        />
      </Panel>
      <Panel
        title="3. SSL certificates"
        actions={
          <div className="flex gap-1.5">
            <Link to={`/domains/certificates/import?domain=${d.name}` as string}>
              <Button>
                <Upload className="size-3.5" /> Import
              </Button>
            </Link>
            <Link to={`/domains/certificates/new?domain=${d.name}` as string}>
              <Button variant="primary">
                <Plus className="size-3.5" /> Request certificate
              </Button>
            </Link>
          </div>
        }
      >
        <CertTable certs={zoneCerts} />
      </Panel>
    </div>
  );
}
