import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Cloud, Play } from "lucide-react";
import { api } from "@/lib/api";
import { PageHeader } from "@/ui/PageHeader";
import { Panel } from "@/ui/Panel";
import { CopyBox } from "@/ui/CopyBox";
import { DataTable } from "@/ui/DataTable";
import { ChipSelect } from "@/ui/choice";
import { Alert, Button, Field, StatusBadge, Toggle } from "@/ui/controls";
import { confirmAction } from "@/ui/dialogs";
import { cn, stack } from "@/ui/cn";
import { errText } from "./lib";
import { globalDNSQuery, type GlobalDNS, type NameServer } from "./globaldns";
import { Combobox } from "@/ui/select";
import { useDomains } from "./lib";

interface CheckItem {
  name: string;
  ok: boolean;
  detail: string;
}

const place = (n: NameServer) =>
  [n.region, n.zone].filter(Boolean).join(" / ") || "place unknown";

/** Choosing the servers that answer for the subdomain. */
function NameServerChoice({
  candidates,
  value,
  onChange,
}: {
  candidates: NameServer[];
  value: string[];
  onChange: (v: string[]) => void;
}) {
  return (
    <div className="flex flex-col gap-1.5">
      <ChipSelect
        label="Name servers"
        value={value}
        onChange={onChange}
        empty="No server has a public IPv4 address yet."
        options={candidates.map((n) => ({
          value: n.node,
          label: `${n.node} · ${place(n)}`,
          title: `${n.address}${n.loadBalancer ? " · load balancer" : ""}`,
        }))}
      />
      {value.length === 1 && (
        <p className="text-warn text-xs">
          One name server is a single point of failure: pick two in different
          places.
        </p>
      )}
    </div>
  );
}

/** Domains › Global DNS: one subdomain handed to SynCloud's own name servers,
    which send each visitor to the nearest region that is up. */
export function GlobalDNSPage() {
  const { data: domains = [] } = useDomains();
  const queries = useQueryClient();
  const { data, error, isLoading } = useQuery(globalDNSQuery);
  const [zone, setZone] = useState("");
  const [picked, setPicked] = useState<string[] | null>(null);
  const [create, setCreate] = useState(true);

  const save = useMutation({
    mutationFn: (body: {
      zone: string;
      nameServers: string[];
      createRecords: boolean;
    }) => api<GlobalDNS>("PUT", "/global-dns", body),
    onSuccess: (v) => {
      queries.setQueryData(globalDNSQuery.queryKey, v);
      setPicked(null);
    },
  });
  const off = useMutation({
    mutationFn: () => api("DELETE", "/global-dns"),
    onSuccess: () => {
      setPicked(null);
      save.reset();
      check.reset();
      void queries.invalidateQueries({ queryKey: globalDNSQuery.queryKey });
    },
  });
  const check = useMutation({
    mutationFn: () =>
      api<{ items: CheckItem[] }>("POST", "/global-dns/check"),
  });

  if (isLoading) return <p className="text-muted text-xs">Loading…</p>;
  if (error || !data)
    return <Alert>{errText(error, "Could not load global DNS")}</Alert>;

  const on = data.zone !== "";
  const current = data.nameServers.map((n) => n.node);
  const servers = picked ?? (on ? current : data.suggested);
  const changed = on && servers.join() !== current.join();
  // Without a provider the records are copied by hand: nothing failed.
  const failed = data.provider ? (save.data?.recordErrors ?? []) : [];
  const turnOff = async () =>
    (await confirmAction(
      `Turn global DNS off? Names under ${data.zone} stop answering at once. Remove its NS and address records at your DNS host afterwards.`,
    )) && off.mutate();

  return (
    <div className={cn("flex flex-col", stack)}>
      <PageHeader
        crumbs={["Domains"]}
        title="Global DNS"
        status={
          <StatusBadge tone={on ? "ok" : "neutral"}>
            {on ? data.zone : "off"}
          </StatusBadge>
        }
        actions={
          on && (
            <Button variant="danger" disabled={off.isPending} onClick={turnOff}>
              Turn off
            </Button>
          )
        }
      />
      <Alert tone="info">
        <div className="flex flex-col gap-0.5">
          <b>Visitors go to the nearest region that is up.</b>
          <span>
            Hand one subdomain to SynCloud. Your load-balancer servers answer for
            it themselves, so it keeps working while the controller is down. The
            rest of your domain stays where it is.
          </span>
        </div>
      </Alert>
      {save.error && <Alert>{errText(save.error, "Could not save")}</Alert>}
      {off.error && <Alert>{errText(off.error, "Could not turn it off")}</Alert>}
      {data.warnings.map((w) => (
        <Alert key={w} tone="warn">
          {w}
        </Alert>
      ))}
      {failed.length > 0 && (
        <Alert tone="warn">
          <div className="flex flex-col gap-0.5">
            <b>Some records were not created.</b>
            {failed.map((f) => (
              <span key={f}>{f}</span>
            ))}
          </div>
        </Alert>
      )}

      {!on && (
        <>
          <Panel
            title="1. The subdomain"
            description="One you use for nothing else. Projects get a name under it."
          >
            <div className="max-w-md">
              <Field label="Subdomain">
                <Combobox
                  suggestions={domains.map((d) => `lb.${d.name}`)}
                  value={zone}
                  onChange={setZone}
                  placeholder="lb.example.com"
                  className="font-mono"
                  spellCheck={false}
                  aria-label="Subdomain"
                />
              </Field>
            </div>
          </Panel>
          <Panel
            title="2. Name servers"
            description="Two servers in different places are suggested. UDP and TCP port 53 must be open to them from anywhere, also at your cloud provider's firewall."
          >
            <NameServerChoice
              candidates={data.candidates}
              value={servers}
              onChange={setPicked}
            />
          </Panel>
          <Panel
            title="3. Records at your DNS host"
            description="A few NS and address records point the subdomain at those servers. You see them after this step."
          >
            <div className="flex flex-col gap-3">
              <Toggle
                checked={create}
                onChange={setCreate}
                label="Create them for me"
                hint="Where a DNS provider is connected for the domain. Otherwise they are listed to copy."
              />
              <div>
                <Button
                  variant="primary"
                  disabled={
                    !zone.trim() || servers.length === 0 || save.isPending
                  }
                  onClick={() =>
                    save.mutate({
                      zone: zone.trim(),
                      nameServers: servers,
                      createRecords: create,
                    })
                  }
                >
                  {save.isPending ? "Turning on…" : "Turn on"}
                </Button>
              </div>
            </div>
          </Panel>
        </>
      )}

      {on && (
        <>
          <Panel
            title="Records at your DNS host"
            description="Keep these where the parent domain is hosted."
            actions={
              data.provider && (
                <Button
                  disabled={save.isPending}
                  onClick={() =>
                    save.mutate({
                      zone: data.zone,
                      nameServers: current,
                      createRecords: true,
                    })
                  }
                >
                  <Cloud className="size-3.5" /> Create them at the provider
                </Button>
              )
            }
          >
            <DataTable
              rows={data.records}
              rowKey={(r) => `${r.type} ${r.name} ${r.value}`}
              columns={[
                {
                  header: "Type",
                  cell: (r) => <span className="font-mono">{r.type}</span>,
                },
                { header: "Name", cell: (r) => <CopyBox value={r.name} /> },
                { header: "Value", cell: (r) => <CopyBox value={r.value} /> },
              ]}
            />
          </Panel>
          <Panel title="Check from the internet">
            <div className="flex flex-col gap-2">
              <div>
                <Button
                  disabled={check.isPending}
                  onClick={() => check.mutate()}
                >
                  <Play className="size-3.5" />{" "}
                  {check.isPending ? "Checking…" : "Check it works"}
                </Button>
              </div>
              {check.error && (
                <Alert>{errText(check.error, "Could not check")}</Alert>
              )}
              {check.data && (
                <ul
                  className="border-line divide-line divide-y border-y text-xs"
                  aria-label="Check results"
                >
                  {check.data.items.map((c) => (
                    <li
                      key={c.name}
                      className="flex flex-wrap items-start gap-2 py-1.5"
                    >
                      <StatusBadge tone={c.ok ? "ok" : "bad"}>
                        {c.ok ? "ok" : "not yet"}
                      </StatusBadge>
                      <span className="shrink-0 font-mono">{c.name}</span>
                      <span className="text-muted min-w-0 flex-1">
                        {c.detail}
                      </span>
                    </li>
                  ))}
                </ul>
              )}
            </div>
          </Panel>
          <Panel title="Name servers">
            <div className="flex flex-col gap-3">
              <ul className="flex flex-col gap-1.5">
                {data.nameServers.map((n) => (
                  <li
                    key={n.node}
                    className="border-line flex flex-wrap items-center gap-x-3 gap-y-1 rounded-sm border px-2 py-1.5 text-xs"
                  >
                    <span className="font-mono">{n.host}</span>
                    <span className="text-muted">on {n.node}</span>
                    <span className="text-faint font-mono">{n.address}</span>
                    <span className="text-faint">{place(n)}</span>
                  </li>
                ))}
              </ul>
              <NameServerChoice
                candidates={data.candidates}
                value={servers}
                onChange={setPicked}
              />
              {changed && (
                <div className="flex flex-wrap items-center gap-2">
                  <Button
                    variant="primary"
                    disabled={servers.length === 0 || save.isPending}
                    onClick={() =>
                      save.mutate({
                        zone: data.zone,
                        nameServers: servers,
                        createRecords: data.provider,
                      })
                    }
                  >
                    Save
                  </Button>
                  <Button onClick={() => setPicked(null)}>Undo</Button>
                  <span className="text-faint text-xs">
                    The records at your DNS host change with them.
                  </span>
                </div>
              )}
            </div>
          </Panel>
          <Panel
            title="Names"
            description="Point a domain at one of these with a CNAME."
          >
            <div className="flex flex-col gap-3 text-xs">
              <ul className="flex flex-col gap-1.5">
                <li className="grid grid-cols-1 items-center gap-1 sm:grid-cols-[14rem_1fr]">
                  <span className="text-muted">The default load balancers</span>
                  <CopyBox value={data.zone} />
                </li>
                {data.projects.map((p) => (
                  <li
                    key={p.project}
                    className="grid grid-cols-1 items-center gap-1 sm:grid-cols-[14rem_1fr]"
                  >
                    <span className="text-muted truncate">
                      Project {p.project}
                    </span>
                    <CopyBox value={p.name} />
                  </li>
                ))}
              </ul>
              <p className="text-muted">
                A bare domain (without www) cannot be a CNAME. Either use your
                DNS host's ALIAS or CNAME flattening record with the same target,
                or keep A records that follow the load balancers (“Keep it
                following the load balancers” on the domain's page); those do not
                pick the nearest region.
              </p>
            </div>
          </Panel>
        </>
      )}
      <p className="text-faint text-xs">
        <a
          href="https://db-ip.com"
          target="_blank"
          rel="noreferrer"
          className="underline"
        >
          IP geolocation by DB-IP
        </a>
        . The database is downloaded once a month and visitors are looked up on
        your own servers.
      </p>
    </div>
  );
}
