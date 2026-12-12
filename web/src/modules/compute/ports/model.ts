import type { Port, Spec } from "@/lib/workloads";

/* One port of a service as the list shows it: what it is, and how clients
   reach it. The spec holds the port itself; its URL and load balancer port
   are the service's routing. Both are edited as one row. */

export type Protocol = "http" | "tcp" | "udp";

/** url: HTTPS address through the load balancer. lbip: a port on the load
    balancer's IP. server: the IP of the server running the task. private:
    only the project's own services. */
export type Reach = "url" | "lbip" | "server" | "private";

export interface PortRow {
  /** Stable identity while the list is edited. */
  id: number;
  name: string;
  protocol: Protocol;
  container: string;
  /** server: the last port of a range ("" = one port). */
  end: string;
  /** server: the number on the server, when not the container's ("3000:80"). */
  serverMode: "same" | "chosen";
  hostPort: string;
  reach: Reach;
  /** url (and lbip with alsoUrl): the generated address and its name. */
  generated: boolean;
  label: string;
  /** Domains to add for a port that does not exist yet. */
  domains: string[];
  /** lbip, http: the port keeps its URL too. */
  alsoUrl: boolean;
  portMode: "same" | "chosen" | "auto";
  publicPort: string;
  allow: string;
  proxyProtocol: boolean;
  tls: boolean;
}

export interface HealthForm {
  type: "none" | "http" | "tcp" | "cmd";
  path: string;
  port: string;
  command: string;
  interval: string;
}

export interface PortsForm {
  /** The whole service on its server's network (needed for over 500 ports). */
  host: boolean;
  rows: PortRow[];
  health: HealthForm;
}

export interface PortRoute {
  port: string;
  container: number;
  protocol: Protocol;
  generated: boolean;
  label?: string;
  host?: string;
  public: boolean;
  publicPort?: number;
  address?: string;
  allow: string[];
  portMode?: "auto" | "chosen";
  proxyProtocol?: boolean;
  tls?: "" | "terminate";
  nodeIP?: boolean;
  hostPort?: number;
  addresses?: string[];
}

export interface RoutingInput {
  generated?: boolean;
  label?: string;
  public?: boolean;
  publicPort?: number;
  allow?: string[];
  proxyProtocol?: boolean;
  tls?: "none" | "terminate";
}

// Rows added in the list; saved rows are numbered by position, so that
// rendering the same service again keeps each row (and what is typed in it).
let nextId = 1000;

export const portRow = (p: Partial<PortRow> = {}): PortRow => ({
  id: nextId++,
  name: "http",
  protocol: "http",
  container: "8080",
  end: "",
  serverMode: "same",
  hostPort: "",
  reach: "url",
  generated: true,
  label: "",
  domains: [],
  alsoUrl: false,
  portMode: "same",
  publicPort: "",
  allow: "",
  proxyProtocol: false,
  tls: false,
  ...p,
});

const defaultHealth: HealthForm = { type: "none", path: "/", port: "", command: "", interval: "10" };

/** A new service: one web port, checked by a TCP connect. */
export const newPortsForm = (): PortsForm => ({
  host: false,
  rows: [portRow()],
  health: { ...defaultHealth, type: "tcp" },
});

/** The form of a spec, its routes and the ports that have custom domains. */
export function portsForm(spec: Spec, routes: PortRoute[] = [], withDomains: string[] = []): PortsForm {
  const host = spec.network === "host";
  const rows = (spec.ports ?? []).map((p, i) => {
    const name = p.name ?? (i === 0 ? "http" : String(p.container));
    const protocol = p.protocol ?? "http";
    const r = routes.find((x) => x.port === name);
    const reach: Reach =
      host || p.nodeIP
        ? "server"
        : r?.public
          ? "lbip"
          : protocol === "http" && (!r || r.generated || withDomains.includes(name))
            ? "url"
            : "private";
    const chosen = r?.public && r.portMode === "chosen";
    return portRow({
      id: i,
      name,
      protocol,
      container: String(p.container),
      end: p.end ? String(p.end) : "",
      serverMode: p.hostPort ? "chosen" : "same",
      hostPort: p.hostPort ? String(p.hostPort) : "",
      reach,
      generated: protocol !== "http" || !r || r.generated || reach !== "url",
      label: r?.label ?? "",
      alsoUrl: reach === "lbip" && protocol === "http" && (!!r?.generated || withDomains.includes(name)),
      portMode: !r?.public ? "same" : chosen ? (r.publicPort === p.container ? "same" : "chosen") : "auto",
      publicPort: r?.public ? String(r.publicPort ?? "") : "",
      allow: (r?.allow ?? []).join(", "),
      proxyProtocol: !!r?.proxyProtocol,
      tls: r?.tls === "terminate",
    });
  });
  return {
    host,
    rows,
    health: {
      type: spec.health?.type ?? "none",
      path: spec.health?.path ?? "/",
      port: spec.health?.port ?? "",
      command: spec.health?.command?.join(" ") ?? "",
      interval: String(spec.health?.interval ?? 10),
    },
  };
}

const nameRE = /^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$/;
const validPort = (v: string) => Number(v) >= 1 && Number(v) <= 65535;

/** The load balancer port a row asks for (0: an automatic one). */
export const publicOf = (r: PortRow) =>
  r.portMode === "auto" ? 0 : Number(r.portMode === "same" ? r.container : r.publicPort);

/** The first port a row opens on its server. */
export const serverPortOf = (r: PortRow, host = false) =>
  !host && r.serverMode === "chosen" ? Number(r.hostPort) : Number(r.container);

/** The last one: a range keeps its length wherever it starts. */
export const serverEndOf = (r: PortRow, host = false) =>
  serverPortOf(r, host) + (r.end ? Math.max(0, Number(r.end) - Number(r.container)) : 0);

/** "3000" or "49160-49200". */
export const serverRange = (r: PortRow, host = false) =>
  r.end ? `${serverPortOf(r, host)}-${serverEndOf(r, host)}` : String(serverPortOf(r, host));

/** What carries a port on the load balancer: http travels over TCP. */
export const transport = (p: Protocol): "tcp" | "udp" => (p === "udp" ? "udp" : "tcp");

export function portsProblem({ host, rows, health }: PortsForm): string {
  if (rows.some((r) => !nameRE.test(r.name))) return "Port names: lowercase letters, digits and dashes.";
  if (new Set(rows.map((r) => r.name)).size !== rows.length) return "Each port needs its own name.";
  if (rows.some((r) => !validPort(r.container))) return "Container ports are 1–65535.";
  const onServer = rows.filter((r) => host || r.reach === "server");
  if (onServer.some((r) => r.protocol === "http"))
    return "On the server's IP a port is TCP or UDP; HTTP goes through the load balancer.";
  if (onServer.some((r) => r.end && (!validPort(r.end) || Number(r.end) <= Number(r.container))))
    return "A range ends above its first port.";
  if (!host && onServer.reduce((n, r) => n + (r.end ? Number(r.end) - Number(r.container) + 1 : 1), 0) > 500)
    return "At most 500 ports on the server's IP; for more, use the server's own network.";
  if (!host && onServer.some((r) => r.serverMode === "chosen" && !(validPort(r.hostPort) && serverEndOf(r) <= 65535)))
    return "Ports on the server are 1–65535.";
  const taken = onServer.flatMap((r) => [{ r, lo: serverPortOf(r, host), hi: serverEndOf(r, host) }]);
  if (taken.some((a, i) => taken.slice(i + 1).some((b) => a.r.protocol === b.r.protocol && a.lo <= b.hi && b.lo <= a.hi)))
    return "Two ports ask for the same port on the server.";
  const lb = rows.filter((r) => !host && r.reach === "lbip");
  if (lb.some((r) => r.portMode === "chosen" && !validPort(r.publicPort))) return "Load balancer ports are 1–65535.";
  const nums = lb.filter((r) => r.portMode !== "auto").map((r) => `${transport(r.protocol)}/${publicOf(r)}`);
  if (new Set(nums).size !== nums.length) return "Two ports ask for the same load balancer port.";
  if (health.type === "http" && !health.path.startsWith("/")) return "The health check path starts with /.";
  if (health.type === "cmd" && !health.command.trim()) return "Give the health check command.";
  if (health.type !== "none" && !(Number(health.interval) >= 1)) return "The health check interval is at least 1 second.";
  return "";
}

/** The spec's part of the form. */
export function portsSpec({ host, rows, health }: PortsForm) {
  const ports: Port[] = rows.map((r) => {
    const server = host || r.reach === "server";
    return {
      name: r.name,
      container: Number(r.container),
      protocol: r.protocol,
      ...(server && r.end ? { end: Number(r.end) } : {}),
      ...(!host && r.reach === "server" ? { nodeIP: true } : {}),
      ...(!host && server && serverPortOf(r) !== Number(r.container) ? { hostPort: serverPortOf(r) } : {}),
    };
  });
  return {
    network: host ? ("host" as const) : ("" as const),
    ports,
    health: health.type === "none" || rows.length === 0
      ? undefined
      : {
          type: health.type,
          path: health.type === "http" ? health.path : undefined,
          port: health.type !== "cmd" && rows.some((r) => r.name === health.port) ? health.port : undefined,
          command: health.type === "cmd" ? ["sh", "-c", health.command.replace(/^sh -c /, "").trim()] : undefined,
          interval: Number(health.interval),
        },
  };
}

const clients = (v: string) => v.split(/[\s,]+/).filter(Boolean);

function routingOf(r: PortRow): RoutingInput {
  const out: RoutingInput = {};
  if (r.protocol === "http") {
    const url = r.reach === "url" || (r.reach === "lbip" && r.alsoUrl);
    out.generated = url && r.generated;
    out.label = out.generated ? r.label.trim() : "";
  }
  if (r.reach !== "lbip") {
    out.public = false;
    return out;
  }
  out.public = true;
  out.publicPort = publicOf(r);
  out.allow = clients(r.allow);
  if (transport(r.protocol) === "tcp") {
    out.proxyProtocol = r.proxyProtocol;
    out.tls = r.tls ? "terminate" : "none";
  }
  return out;
}

/** The routing changes to save: ports whose row differs from how they are now.
    A port on the server's IP has only its allowed clients. */
export function routingChanges(form: PortsForm, was?: PortsForm): Record<string, RoutingInput> {
  const out: Record<string, RoutingInput> = {};
  for (const r of form.rows) {
    const old = was?.rows.find((x) => x.name === r.name);
    const onServer = form.host || r.reach === "server";
    const wasOnServer = !!old && (was!.host || old.reach === "server");
    if (onServer) {
      const allow = clients(r.allow);
      // A port coming from the load balancer keeps its list there: send what
      // the row says, even when that is nobody in particular.
      const changed = !old ? allow.length > 0 : !wasOnServer || allow.join() !== clients(old.allow).join();
      if (changed) out[r.name] = { allow };
      continue;
    }
    const next = routingOf(r);
    // A new port starts with its generated address and no load balancer port.
    // One coming back from the server's IP may have kept an old port there,
    // so what it asks for is always sent.
    const before: RoutingInput | undefined = !old
      ? r.protocol === "http"
        ? { generated: true, label: "", public: false }
        : { public: false }
      : wasOnServer
        ? undefined
        : routingOf(old);
    if (JSON.stringify(next) !== JSON.stringify(before)) out[r.name] = next;
  }
  return out;
}

/** The spec with the form's ports, keeping what the list does not show (a
    health check's timeouts, an exec-form command), so that saving only an
    address does not change the spec. */
export function withPorts<T extends Spec>(spec: T, form: PortsForm): T {
  const next = portsSpec(form);
  const old = spec.health;
  let health: Spec["health"] = next.health;
  if (health && old?.type === health.type) {
    const same = old.command?.join(" ") === form.health.command;
    health = { ...old, ...health, ...(same ? { command: old.command } : {}) };
  }
  return { ...spec, network: next.network, ports: next.ports, health };
}
