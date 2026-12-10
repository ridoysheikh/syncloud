import { Plus, Trash2 } from "lucide-react";
import type { Port, Spec } from "@/lib/workloads";
import { Button, IconButton, Input } from "@/ui/controls";
import { ChoiceField, Segmented } from "@/ui/choice";
import { Select } from "@/ui/select";

/* The network part of a task definition: private or node network, the ports
   and the health check. Shared by the Networking and Spec tabs. */

const nameRE = /^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$/;

export interface PortsForm {
  host: boolean;
  ports: Required<Port>[];
  health: {
    type: "none" | "http" | "tcp" | "cmd";
    path: string;
    port: string;
    command: string;
    interval: string;
  };
}

export const portsForm = (spec: Spec): PortsForm => ({
  host: spec.network === "host",
  ports: (spec.ports ?? []).map((p, i) => ({
    name: p.name ?? (i === 0 ? "http" : `port${i + 1}`),
    container: p.container,
    protocol: p.protocol ?? "http",
    end: p.end ?? 0,
  })),
  health: {
    type: spec.health?.type ?? "none",
    path: spec.health?.path ?? "/",
    port: spec.health?.port ?? "",
    command: spec.health?.command?.join(" ") ?? "",
    interval: String(spec.health?.interval ?? 10),
  },
});

export function portsProblem({ host, ports, health }: PortsForm): string {
  const names = ports.map((p) => p.name);
  if (ports.some((p) => !nameRE.test(p.name)))
    return "Port names: lowercase letters, digits and dashes.";
  if (new Set(names).size !== names.length) return "Each port needs its own name.";
  if (ports.some((p) => !(p.container >= 1 && p.container <= 65535)))
    return "Ports are 1–65535.";
  if (host && ports.some((p) => p.protocol === "http"))
    return "On the node's IP, ports are TCP or UDP.";
  if (host && ports.some((p) => p.end && (p.end <= p.container || p.end > 65535)))
    return "A range ends above its first port.";
  if (health.type === "http" && !health.path.startsWith("/"))
    return "The health check path starts with /.";
  if (health.type === "cmd" && !health.command.trim())
    return "Give the health check command.";
  if (health.type !== "none" && !(Number(health.interval) >= 1))
    return "The health check interval is at least 1 second.";
  return "";
}

export function portsSpec({ host, ports, health }: PortsForm) {
  return {
    network: host ? ("host" as const) : ("" as const),
    ports: ports.map(({ end, ...p }) => (host && end ? { ...p, end } : p)),
    health:
      health.type === "none"
        ? undefined
        : {
            type: health.type,
            path: health.type === "http" ? health.path : undefined,
            port: health.type !== "cmd" && health.port ? health.port : undefined,
            command:
              health.type === "cmd"
                ? ["sh", "-c", health.command.trim()]
                : undefined,
            interval: Number(health.interval),
          },
  };
}

function Labelled({
  label,
  grow,
  children,
}: {
  label: string;
  grow?: boolean;
  children: React.ReactNode;
}) {
  return (
    <label
      className={
        grow ? "flex min-w-48 flex-1 flex-col gap-0.5" : "flex flex-col gap-0.5"
      }
    >
      <span className="text-faint text-xs">{label}</span>
      {children}
    </label>
  );
}

export function PortsFields({
  value,
  onChange,
}: {
  value: PortsForm;
  onChange: (v: PortsForm) => void;
}) {
  const { host, ports, health } = value;
  const setPorts = (next: PortsForm["ports"]) =>
    onChange({ ...value, ports: next });
  const update = (i: number, p: Partial<Port>) =>
    setPorts(ports.map((x, j) => (j === i ? { ...x, ...p } : x)));
  const setHealth = (p: Partial<PortsForm["health"]>) =>
    onChange({ ...value, health: { ...health, ...p } });
  return (
    <>
      <ChoiceField
        label="Network"
        hint={
          host
            ? "Tasks use their node's network: clients connect to the node's IP with their real address. No load balancer, domains or private service name; one task per node, and only the ports below are opened."
            : "Tasks join the private network. HTTP ports get addresses and domains; TCP and UDP ports are private, or public through the load balancer."
        }
      >
        <div>
          <Segmented
            label="Network"
            value={host ? "host" : "private"}
            onChange={(v) =>
              onChange({
                ...value,
                host: v === "host",
                ports:
                  v === "host"
                    ? ports.map((p) =>
                        p.protocol === "http" ? { ...p, protocol: "tcp" } : p,
                      )
                    : ports,
              })
            }
            options={[
              { value: "private", label: "Private + load balancer" },
              { value: "host", label: "Node IP (TURN, SIP…)" },
            ]}
          />
        </div>
      </ChoiceField>
      {ports.length === 0 && (
        <p className="text-muted text-xs">
          No ports: the service is reached by nothing (a worker).
        </p>
      )}
      {ports.map((p, i) => (
        <div key={i} className="flex flex-wrap items-end gap-1.5">
          <Labelled label="Name">
            <Input
              value={p.name}
              onChange={(e) => update(i, { name: e.target.value.trim() })}
              className="w-32 font-mono"
              spellCheck={false}
            />
          </Labelled>
          <Labelled label={host ? "Port" : "Container port"}>
            <Input
              value={String(p.container || "")}
              inputMode="numeric"
              onChange={(e) =>
                update(i, { container: Number(e.target.value) || 0 })
              }
              className="w-28 font-mono"
            />
          </Labelled>
          {host && (
            <Labelled label="Up to (range)">
              <Input
                value={String(p.end || "")}
                inputMode="numeric"
                placeholder="one port"
                onChange={(e) =>
                  update(i, { end: Number(e.target.value) || 0 })
                }
                className="w-28 font-mono"
              />
            </Labelled>
          )}
          <Labelled label="Protocol">
            <Select
              value={p.protocol}
              onChange={(v) => update(i, { protocol: v as Port["protocol"] })}
            >
              {!host && <option value="http">HTTP</option>}
              <option value="tcp">TCP</option>
              <option value="udp">UDP</option>
            </Select>
          </Labelled>
          <IconButton
            label="Remove port"
            onClick={() => setPorts(ports.filter((_, j) => j !== i))}
          >
            <Trash2 className="size-3.5" />
          </IconButton>
        </div>
      ))}
      <div>
        <Button
          variant="ghost"
          onClick={() =>
            setPorts([
              ...ports,
              {
                name: `port${ports.length + 1}`,
                container: 0,
                protocol: host ? "tcp" : "http",
                end: 0,
              },
            ])
          }
        >
          <Plus className="size-3.5" /> Add port
        </Button>
      </div>
      <section className="flex flex-col gap-1.5">
        <h3 className="text-xs font-medium">Health check</h3>
        <p className="text-faint text-xs">
          Tasks receive traffic only once healthy, and an unhealthy task is
          replaced. Deployments wait for the new tasks to be healthy.
        </p>
        <div className="flex flex-wrap items-end gap-1.5">
          <Labelled label="Type">
            <Select
              value={health.type}
              onChange={(v) =>
                setHealth({ type: v as PortsForm["health"]["type"] })
              }
            >
              <option value="none">None</option>
              <option value="http">HTTP request</option>
              <option value="tcp">TCP connect</option>
              <option value="cmd">Command</option>
            </Select>
          </Labelled>
          {health.type === "http" && (
            <Labelled label="Path">
              <Input
                value={health.path}
                onChange={(e) => setHealth({ path: e.target.value })}
                className="w-48 font-mono"
                spellCheck={false}
              />
            </Labelled>
          )}
          {(health.type === "http" || health.type === "tcp") && (
            <Labelled label="Port">
              <Select value={health.port} onChange={(v) => setHealth({ port: v })}>
                <option value="">first port</option>
                {ports.map((p) => (
                  <option key={p.name} value={p.name}>
                    {p.name}
                  </option>
                ))}
              </Select>
            </Labelled>
          )}
          {health.type === "cmd" && (
            <Labelled label="Command (sh -c)" grow>
              <Input
                value={health.command}
                onChange={(e) => setHealth({ command: e.target.value })}
                placeholder="pg_isready"
                className="font-mono"
                spellCheck={false}
              />
            </Labelled>
          )}
          {health.type !== "none" && (
            <Labelled label="Every (s)">
              <Input
                value={health.interval}
                inputMode="numeric"
                onChange={(e) => setHealth({ interval: e.target.value })}
                className="w-20"
              />
            </Labelled>
          )}
        </div>
      </section>
    </>
  );
}
