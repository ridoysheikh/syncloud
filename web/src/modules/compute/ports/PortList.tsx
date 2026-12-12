import { useState, type ReactNode } from "react";
import { ExternalLink, Plus, Trash2 } from "lucide-react";
import { Button, Field, IconButton, Input, Toggle } from "@/ui/controls";
import { ChoiceField, Segmented } from "@/ui/choice";
import { Select } from "@/ui/select";
import { cn } from "@/ui/cn";
import { useBaseDomain } from "@/modules/databases/Network";
import { DomainPicker } from "@/modules/domains/DomainPicker";
import { DomainsPanel } from "../DomainsPanel";
import { PortCheckHint, presets, ServerPortHint, usePortCheck } from "../publicPorts";
import {
  serverEndOf,
  serverPortOf,
  serverRange,
  portRow,
  publicOf,
  transport,
  type HealthForm,
  type PortRoute,
  type PortRow,
  type PortsForm,
  type Protocol,
  type Reach,
} from "./model";

/* The one list of a service's ports: each port is a group headed by what it is
   and how clients reach it, with its settings in labelled parts under that.
   The wizard, the Spec tab and the Networking tab all show this list. */

const digits = (v: string) => v.replace(/\D/g, "");

/** What is saved of an existing service, for live addresses and domains. */
export interface SavedPorts {
  path: string;
  dnsName: string;
  routes: PortRoute[];
}

/** Servers whose clients come on fixed ports: TURN and SIP on the server's
    IP, the others through the load balancer. */
const serverPresets: { id: string; label: string; rows: () => PortRow[] }[] = [
  {
    id: "turn",
    label: "TURN / STUN (coturn)",
    rows: () =>
      (
        [
          ["stun", "udp", "3478", ""],
          ["stun-tcp", "tcp", "3478", ""],
          ["turns", "tcp", "5349", ""],
          ["relay", "udp", "49160", "49200"],
        ] as const
      ).map(([name, protocol, container, end]) => portRow({ name, protocol, container, end, reach: "server" })),
  },
  {
    id: "sip",
    label: "SIP / media server",
    rows: () => [
      portRow({ name: "sip", protocol: "udp", container: "5060", reach: "server" }),
      portRow({ name: "rtp", protocol: "udp", container: "10000", end: "10200", reach: "server" }),
    ],
  },
  ...presets.map((p) => ({
    id: p.id,
    label: p.label,
    rows: () =>
      p.ports.map((x) =>
        portRow({
          name: x.name,
          protocol: x.protocol,
          container: String(x.port),
          reach: "lbip",
          tls: !!x.tls,
          proxyProtocol: !!x.proxyProtocol,
        }),
      ),
  })),
];

const reachLabel: Record<Reach, string> = {
  url: "URL",
  lbip: "Load balancer IP",
  server: "Server IP",
  private: "Private",
};

/** How a port is reached, as its heading says it. */
const reachSummary: Record<Reach, string> = {
  url: "reached by URL",
  lbip: "reached on the load balancer's IP",
  server: "reached on the server's IP",
  private: "private to the project",
};

const reachesOf = (p: Protocol): Reach[] =>
  p === "http" ? ["url", "lbip", "private"] : ["lbip", "server", "private"];

/** The row after its type changes: keep how it is reached when it still can. */
function retype(r: PortRow, protocol: Protocol): Partial<PortRow> {
  const reach = reachesOf(protocol).includes(r.reach) ? r.reach : protocol === "http" ? "url" : "lbip";
  return {
    protocol,
    reach,
    generated: true,
    ...(protocol === "udp" ? { tls: false, proxyProtocol: false } : {}),
  };
}

export function PortList({
  value,
  onChange,
  project,
  env,
  service,
  saved,
}: {
  value: PortsForm;
  onChange: (v: PortsForm) => void;
  project: string;
  env: string;
  service: string;
  saved?: SavedPorts;
}) {
  const { rows, host } = value;
  const [preset, setPreset] = useState("");
  const setRows = (next: PortRow[]) => onChange({ ...value, rows: next });
  const free = (stem: string) => {
    let name = stem;
    for (let i = 2; rows.some((r) => r.name === name); i++) name = `${stem}${i}`;
    return name;
  };
  const add = () =>
    setRows([
      ...rows,
      !host && !rows.some((r) => r.protocol === "http")
        ? portRow({ name: free("http") })
        : portRow({ name: free("port"), protocol: "tcp", container: "", reach: host ? "server" : "lbip" }),
    ]);
  const fill = (id: string) => {
    setPreset(id);
    const found = serverPresets.find((p) => p.id === id);
    if (!found) return;
    const names = new Set(found.rows().map((r) => r.name));
    // The preset replaces an untouched web port; other rows stay.
    const kept = rows.filter((r) => !names.has(r.name) && !(r.name === "http" && r.container === "8080" && !saved));
    onChange({ ...value, rows: [...kept, ...found.rows()] });
  };
  const allServer = rows.length > 0 && rows.every((r) => r.reach === "server");
  return (
    <div className="flex min-w-0 flex-col gap-4">
      {rows.length === 0 && (
        <p className="text-muted text-xs">No ports: nothing reaches the service (a worker).</p>
      )}
      {rows.length > 0 && (
        <div className="divide-line-strong flex flex-col divide-y">
          {rows.map((r) => (
            <Row
              key={r.id}
              r={r}
              host={host}
              project={project}
              env={env}
              service={service}
              saved={saved}
              firstHttp={rows.find((x) => x.protocol === "http")?.id === r.id}
              onChange={(p) => setRows(rows.map((x) => (x.id === r.id ? { ...x, ...p } : x)))}
              onRemove={() => setRows(rows.filter((x) => x.id !== r.id))}
            />
          ))}
        </div>
      )}
      <div className={cn("flex flex-col gap-3", rows.length > 0 && "border-line-strong border-t pt-3")}>
        <div className="flex flex-wrap items-center gap-1.5">
          <Button onClick={add}>
            <Plus className="size-3.5" /> Add port
          </Button>
          <Select
            aria-label="Add the ports of a common server"
            value={preset}
            onChange={fill}
            placeholder="Add a common server's ports…"
            options={serverPresets.map((p) => ({ value: p.id, label: p.label }))}
            className="w-64 max-w-full"
          />
        </div>
        {(host || allServer) && (
          <Toggle
            checked={host}
            onChange={(v) => onChange({ ...value, host: v })}
            label="Run on the server's own network"
            hint="Only for more than 500 ports, or apps that fail behind port publishing. The service then has no private name, URL or load balancer."
          />
        )}
      </div>
      {rows.length > 0 && <Health value={value.health} rows={rows} onChange={(health) => onChange({ ...value, health })} />}
    </div>
  );
}

/** One part of a port's settings: its name on the left when there is room. */
function Part({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="grid min-w-0 grid-cols-1 gap-x-4 gap-y-1.5 @2xl:grid-cols-[8rem_minmax(0,1fr)]">
      <h4 className="text-muted text-xs font-semibold">{title}</h4>
      <div className="flex min-w-0 flex-col gap-2">{children}</div>
    </div>
  );
}

/** The addresses a saved port has now. */
function Addresses({ of }: { of: string[] }) {
  if (of.length === 0) return null;
  return (
    <div className="flex flex-col gap-0.5 text-xs">
      {of.map((a) =>
        a.startsWith("https://") ? (
          <a key={a} href={a} target="_blank" rel="noreferrer" className="text-fg hover:text-accent inline-flex items-center gap-1 font-mono">
            <span className="break-all">{a}</span>
            <ExternalLink className="size-3 shrink-0" />
          </a>
        ) : (
          <span key={a} className="text-fg font-mono break-all">
            {a}
          </span>
        ),
      )}
    </div>
  );
}

function Row({
  r,
  host,
  project,
  env,
  service,
  saved,
  firstHttp,
  onChange,
  onRemove,
}: {
  r: PortRow;
  host: boolean;
  project: string;
  env: string;
  service: string;
  saved?: SavedPorts;
  firstHttp: boolean;
  onChange: (p: Partial<PortRow>) => void;
  onRemove: () => void;
}) {
  const reach: Reach = host ? "server" : r.reach;
  const base = useBaseDomain();
  const route = saved?.routes.find((x) => x.port === r.name && x.protocol === r.protocol);
  const check = usePortCheck(
    project,
    transport(r.protocol),
    reach === "lbip" ? publicOf(r) : 0,
    saved ? { environment: env, service } : undefined,
  );
  const serverPort = serverPortOf(r, host);
  const serverCheck = usePortCheck(
    project,
    transport(r.protocol),
    reach === "server" ? serverPort : 0,
    saved ? { environment: env, service } : undefined,
    { end: serverEndOf(r, host) },
  );
  const wantsUrl = reach === "url" || (reach === "lbip" && r.protocol === "http" && r.alsoUrl);
  // Domains of a port that already serves HTTP are managed here and now; a
  // new port takes one domain, added when it is saved.
  const domainsPath = route?.protocol === "http" && !route.nodeIP ? saved?.path : undefined;
  const addresses = !route
    ? []
    : reach === "server"
      ? (route.addresses ?? [])
      : [
          ...(wantsUrl && route.host ? [`https://${route.host}`] : []),
          ...(reach === "lbip" && route.address ? [route.address] : []),
          ...(reach === "private" && saved?.dnsName ? [`${saved.dnsName}:${r.container}`] : []),
        ];
  // The web addresses go with the web address settings, the rest with how the
  // port is reached.
  const links = wantsUrl ? addresses.filter((a) => a.startsWith("https://")) : [];
  return (
    <section className="@container flex min-w-0 flex-col gap-4 py-4 first:pt-0 last:pb-0">
      <header className="flex items-start justify-between gap-2">
        <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-0.5">
          <h3 className="text-fg font-mono text-sm font-semibold break-all">{r.name || "unnamed"}</h3>
          <span className="text-muted text-xs">
            {r.protocol.toUpperCase()} · {r.container ? `container port ${r.container}` : "no container port yet"}
            {reach === "server" && r.end ? `-${r.end}` : ""} · {reachSummary[reach]}
            {reach === "lbip" && wantsUrl ? " and by URL" : ""}
          </span>
        </div>
        <IconButton label={`Remove port ${r.name}`} onClick={onRemove}>
          <Trash2 className="size-3.5" />
        </IconButton>
      </header>

      <Part title="The port">
        <div className="flex flex-wrap items-end gap-2">
          <Field label="Name">
            <Input
              value={r.name}
              onChange={(e) => onChange({ name: e.target.value.toLowerCase().trim() })}
              className="w-28 font-mono"
              spellCheck={false}
            />
          </Field>
          <Field label="Type">
            <Select value={r.protocol} onChange={(v) => onChange(retype(r, v as Protocol))} className="w-24">
              {!host && <option value="http">HTTP</option>}
              <option value="tcp">TCP</option>
              <option value="udp">UDP</option>
            </Select>
          </Field>
          <Field label="Container port">
            <Input
              value={r.container}
              onChange={(e) => onChange({ container: digits(e.target.value) })}
              inputMode="numeric"
              className="w-24 font-mono"
            />
          </Field>
          {reach === "server" && (
            <Field label="Up to (range)">
              <Input
                value={r.end}
                onChange={(e) => onChange({ end: digits(e.target.value) })}
                inputMode="numeric"
                placeholder="one port"
                className="w-28 font-mono"
              />
            </Field>
          )}
        </div>
      </Part>

      <Part title="How it is reached">
        {(!host || reach === "lbip" || reach === "server") && (
          <div className="flex flex-wrap items-end gap-2">
            {!host && (
              <ChoiceField label="Reached by">
                <Segmented
                  label="Reached by"
                  value={reach}
                  onChange={(v) => onChange({ reach: v, generated: true })}
                  options={reachesOf(r.protocol).map((v) => ({ value: v, label: reachLabel[v] }))}
                />
              </ChoiceField>
            )}
            {reach === "server" && !host && (
              <>
                <ChoiceField label="Port on the server">
                  <Segmented
                    label="Port on the server"
                    value={r.serverMode}
                    onChange={(serverMode) => onChange({ serverMode, hostPort: r.hostPort || r.container })}
                    options={[
                      { value: "same", label: "Same" },
                      { value: "chosen", label: "Choose" },
                    ]}
                  />
                </ChoiceField>
                {r.serverMode === "chosen" && (
                  <Field label={r.end ? "First port" : "Number"}>
                    <Input
                      value={r.hostPort}
                      onChange={(e) => onChange({ hostPort: digits(e.target.value) })}
                      inputMode="numeric"
                      className="w-24 font-mono"
                    />
                  </Field>
                )}
              </>
            )}
            {reach === "lbip" && (
              <>
                <ChoiceField label="Port on the load balancer">
                  <Segmented
                    label="Port on the load balancer"
                    value={r.portMode}
                    onChange={(portMode) => onChange({ portMode, publicPort: r.publicPort || r.container })}
                    options={[
                      { value: "same", label: "Same" },
                      { value: "chosen", label: "Choose" },
                      { value: "auto", label: "Automatic" },
                    ]}
                  />
                </ChoiceField>
                {r.portMode === "chosen" && (
                  <Field label="Number">
                    <Input
                      value={r.publicPort}
                      onChange={(e) => onChange({ publicPort: digits(e.target.value) })}
                      inputMode="numeric"
                      className="w-24 font-mono"
                    />
                  </Field>
                )}
              </>
            )}
          </div>
        )}
        {reach === "server" && (
          <span className="text-faint text-xs">
            <ServerPortHint check={serverCheck} port={serverPort} />
            {serverPort !== Number(r.container) && ` Server port ${serverRange(r, host)} reaches container port ${r.container}.`}
          </span>
        )}
        {reach === "lbip" && (
          <span className="text-faint text-xs">
            {r.portMode === "auto" ? "A free port from 20000–20999 is assigned." : <PortCheckHint check={check} port={publicOf(r)} />}
          </span>
        )}
        <Addresses of={addresses.filter((a) => !links.includes(a))} />
        {reach === "lbip" && (
          <>
            <Field label="Allowed clients" hint="Addresses or CIDRs, comma separated. Empty: anyone.">
              <Input
                value={r.allow}
                onChange={(e) => onChange({ allow: e.target.value })}
                placeholder="anyone"
                className="w-80 max-w-full font-mono"
                spellCheck={false}
              />
            </Field>
            {r.protocol !== "udp" && (
              <>
                <Toggle
                  checked={r.tls}
                  disabled={!base && !r.tls}
                  onChange={(tls) => onChange({ tls })}
                  label="TLS at the load balancer"
                  hint={base ? "The load balancer ends TLS and sends plain TCP to the app." : "Needs the platform's domain (Settings → Domain)."}
                />
                <Toggle
                  checked={r.proxyProtocol}
                  onChange={(proxyProtocol) => onChange({ proxyProtocol })}
                  label="Real client IP (PROXY protocol)"
                  hint="The app must support PROXY protocol, or every connection fails."
                />
              </>
            )}
            {r.protocol === "http" && (
              <Toggle checked={r.alsoUrl} onChange={(alsoUrl) => onChange({ alsoUrl, generated: true })} label="Also serve it at a URL" />
            )}
          </>
        )}
        {reach === "server" && (
          <>
            <Field
              label="Allowed clients"
              hint="The server's firewall lets only these in (addresses or CIDRs, comma separated). Empty: anyone."
            >
              <Input
                value={r.allow}
                onChange={(e) => onChange({ allow: e.target.value })}
                placeholder="anyone"
                className="w-80 max-w-full font-mono"
                spellCheck={false}
              />
            </Field>
            <span className="text-faint text-xs">
              Opened on the IP of the server running the task, with the client's real address. Its rule is listed on that
              server's Firewall page. One task per server; the app gets that IP in SYNCLOUD_NODE_IP.
            </span>
          </>
        )}
        {reach === "private" && (
          <span className="text-faint text-xs">
            Only this project's services, at {saved?.dnsName || `${service || "NAME"}.${env}.${project}.syncloud.internal`}:{r.container}.
          </span>
        )}
      </Part>

      {wantsUrl && (
        <Part title="Its web address">
          <Addresses of={links} />
          <Toggle
            checked={r.generated}
            onChange={(generated) => onChange({ generated })}
            label="Generated address"
            hint={r.generated ? "HTTPS on 80/443 through the load balancer." : "Off: reached through its own domains only."}
          />
          {r.generated && (
            <Field label="Short name (optional)" hint="Serve it at NAME.<platform domain> instead of the generated name.">
              <Input
                value={r.label}
                onChange={(e) => onChange({ label: e.target.value.toLowerCase().trim() })}
                placeholder="shop"
                className="w-56 font-mono"
                spellCheck={false}
              />
            </Field>
          )}
          {domainsPath ? (
            <DomainsPanel path={domainsPath} httpPorts={[r.name]} only={r.name} redirects={firstHttp} />
          ) : (
            <div className="flex flex-col gap-1">
              <span className="text-muted text-xs">Your own domain (optional)</span>
              <DomainPicker project={project} value={r.domain} onChange={(domain) => domain !== r.domain && onChange({ domain })} />
            </div>
          )}
        </Part>
      )}
    </section>
  );
}

function Health({ value: h, rows, onChange }: { value: HealthForm; rows: PortRow[]; onChange: (h: HealthForm) => void }) {
  const target = rows.find((r) => r.name === h.port) ?? rows[0]!;
  const options: { value: HealthForm["type"]; label: string }[] = [
    { value: "none", label: "None" },
    ...(target.protocol === "udp" ? [] : [{ value: "tcp" as const, label: "TCP connect" }]),
    ...(target.protocol === "http" ? [{ value: "http" as const, label: "HTTP request" }] : []),
    { value: "cmd", label: "Command" },
  ];
  const type = options.some((o) => o.value === h.type) ? h.type : "none";
  return (
    <section className="border-line-strong flex flex-col gap-2 border-t pt-3">
      <div className="flex flex-col gap-0.5">
        <h3 className="text-fg text-sm font-semibold">Health check</h3>
        <p className="text-faint text-xs">Tasks get traffic once healthy, and unhealthy ones are replaced.</p>
      </div>
      <div className="flex flex-wrap items-end gap-2">
        <Segmented label="Health check" value={type} onChange={(t) => onChange({ ...h, type: t })} options={options} />
        {rows.length > 1 && type !== "cmd" && (
          <Field label="Port">
            <Select value={h.port} onChange={(port) => onChange({ ...h, port })} className="w-32">
              <option value="">first port</option>
              {rows.map((r) => (
                <option key={r.id} value={r.name}>
                  {r.name}
                </option>
              ))}
            </Select>
          </Field>
        )}
        {type === "http" && (
          <Field label="Path">
            <Input value={h.path} onChange={(e) => onChange({ ...h, path: e.target.value })} className="w-48 font-mono" spellCheck={false} />
          </Field>
        )}
        {type === "cmd" && (
          <Field label="Command (exit 0 = healthy)">
            <Input
              value={h.command}
              onChange={(e) => onChange({ ...h, command: e.target.value })}
              placeholder="pg_isready -q"
              className="w-72 max-w-full font-mono"
              spellCheck={false}
            />
          </Field>
        )}
        {type !== "none" && (
          <Field label="Every (s)">
            <Input value={h.interval} onChange={(e) => onChange({ ...h, interval: digits(e.target.value) })} inputMode="numeric" className="w-20" />
          </Field>
        )}
      </div>
    </section>
  );
}
