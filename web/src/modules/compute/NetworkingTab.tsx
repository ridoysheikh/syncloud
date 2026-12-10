import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, ApiError } from "@/lib/api";
import type { Spec } from "@/lib/workloads";
import { Panel } from "@/ui/Panel";
import {
  Alert,
  Button,
  Field,
  Input,
  StatusBadge,
  Toggle,
} from "@/ui/controls";
import { confirmDialog } from "@/ui/dialogs";
import { cn, gap } from "@/ui/cn";
import { DomainsPanel } from "./DomainsPanel";
import { ChoiceField, Segmented } from "@/ui/choice";
import { PortCheckHint, portUsable, usePortCheck } from "./publicPorts";
import { PortsFields, portsForm, portsProblem, portsSpec } from "./PortsFields";
import { useBaseDomain } from "@/modules/databases/Network";

/* Service › Networking (Phase 15c): ports, addresses and custom domains. */

export interface PortRoute {
  port: string;
  container: number;
  protocol: "http" | "tcp" | "udp";
  generated: boolean;
  label?: string;
  host?: string;
  public: boolean;
  publicPort?: number;
  address?: string;
  allow: string[];
  /** How the public port was picked (Phase 26). */
  portMode?: "auto" | "chosen";
  /** TCP: PROXY protocol to the app, TLS at the load balancer. */
  proxyProtocol?: boolean;
  tls?: "" | "terminate";
}

/** project, environment and service of a service's API path. */
const ownerOf = (path: string) => {
  const m = /^\/projects\/([^/]+)\/environments\/([^/]+)\/services\/([^/]+)/.exec(path);
  return m ? { project: m[1] ?? "", environment: m[2] ?? "", service: m[3] ?? "" } : undefined;
};

const errText = (e: unknown, fallback: string) =>
  e instanceof ApiError ? e.message : fallback;


/** The platform-set fields are not part of what the user edits. */
function ownSpec(spec: Spec) {
  const {
    sharedEnv: _,
    s3: _s3,
    redeployedAt: _r,
    ...own
  } = spec as Spec & { s3?: unknown };
  return own;
}

/** The network, ports and health check (saving makes a revision). */
function PortsPanel({ path, spec }: { path: string; spec: Spec }) {
  const qc = useQueryClient();
  const [form, setForm] = useState(() => portsForm(spec));
  const [dirty, setDirty] = useState(false);
  const problem = portsProblem(form);
  const save = useMutation({
    mutationFn: () => api("PUT", path, { ...ownSpec(spec), ...portsSpec(form) }),
    onSuccess: () => {
      setDirty(false);
      void qc.invalidateQueries({ queryKey: ["services"] });
      void qc.invalidateQueries({ queryKey: ["routing", path] });
    },
  });
  return (
    <Panel
      title="Network and ports"
      actions={
        <Button
          variant="primary"
          disabled={!dirty || !!problem || save.isPending}
          onClick={() => save.mutate()}
        >
          {save.isPending ? "Deploying…" : "Save and deploy"}
        </Button>
      }
    >
      <div className={cn("flex flex-col", gap)}>
        <PortsFields
          value={form}
          onChange={(v) => {
            setDirty(true);
            setForm(v);
          }}
        />
        {dirty && problem && <Alert tone="warn">{problem}</Alert>}
        {save.error && (
          <Alert>{errText(save.error, "Could not save the ports")}</Alert>
        )}
      </div>
    </Panel>
  );
}

/** Generated addresses and labels (http), public ports (tcp, udp). */
function AddressesPanel({ path }: { path: string }) {
  const qc = useQueryClient();
  const key = ["routing", path];
  const q = useQuery({
    queryKey: key,
    queryFn: async () =>
      (await api<{ items: PortRoute[] }>("GET", `${path}/routing`)).items,
  });
  const save = useMutation({
    mutationFn: (ports: Record<string, unknown>) =>
      api<{ items: PortRoute[] }>("PUT", `${path}/routing`, { ports }),
    onSuccess: (out) => {
      qc.setQueryData(key, out.items);
      void qc.invalidateQueries({ queryKey: ["services"] });
    },
  });
  const routes = q.data ?? [];
  return (
    <Panel title="Addresses" flush>
      <div className="divide-line flex flex-col divide-y">
        {routes.length === 0 && !q.isLoading && (
          <p className="text-muted p-3 text-xs">
            The service has no ports to reach.
          </p>
        )}
        {routes.map((r) =>
          r.protocol === "http" ? (
            <HttpAddress
              key={r.port}
              r={r}
              pending={save.isPending}
              onSave={(x) => save.mutate({ [r.port]: x })}
            />
          ) : (
            <PublicPort
              key={`${r.port}:${r.publicPort ?? 0}:${r.proxyProtocol}:${r.tls}`}
              r={r}
              path={path}
              pending={save.isPending}
              onSave={(x) => save.mutate({ [r.port]: x })}
            />
          ),
        )}
      </div>
      {save.error && (
        <div className="p-2">
          <Alert>{errText(save.error, "Could not change the address")}</Alert>
        </div>
      )}
    </Panel>
  );
}

function PortHeading({ r }: { r: PortRoute }) {
  return (
    <div className="flex flex-wrap items-center gap-1.5 text-xs">
      <span className="font-mono font-medium">{r.port}</span>
      <StatusBadge tone="neutral">
        {r.protocol.toUpperCase()} {r.container}
      </StatusBadge>
    </div>
  );
}

function HttpAddress({
  r,
  pending,
  onSave,
}: {
  r: PortRoute;
  pending: boolean;
  onSave: (x: { generated?: boolean; label?: string }) => void;
}) {
  const [label, setLabel] = useState(r.label ?? "");
  const changed = label.trim() !== (r.label ?? "");
  return (
    <div className="flex flex-col gap-2 p-3">
      <PortHeading r={r} />
      <Toggle
        checked={r.generated}
        disabled={pending}
        onChange={(v) => onSave({ generated: v })}
        label="Generated address"
        hint={
          r.generated && r.host ? (
            <span className="font-mono break-all">{r.host}</span>
          ) : (
            "Off: the port is reached only through its custom domains."
          )
        }
      />
      {r.generated && (
        <div className="flex flex-wrap items-end gap-1.5">
          <Field
            label="Label"
            hint="A short name instead of the generated one: LABEL.<base domain>. Empty: the generated name."
          >
            <Input
              value={label}
              onChange={(e) => setLabel(e.target.value.toLowerCase())}
              placeholder="shop"
              className="w-56 font-mono"
              spellCheck={false}
            />
          </Field>
          <Button
            disabled={!changed || pending}
            onClick={() => onSave({ label: label.trim() })}
          >
            Save label
          </Button>
        </div>
      )}
    </div>
  );
}

interface PublicPortInput {
  public?: boolean;
  allow?: string[];
  publicPort?: number;
  proxyProtocol?: boolean;
  tls?: "none" | "terminate";
}

function PublicPort({
  r,
  path,
  pending,
  onSave,
}: {
  r: PortRoute;
  path: string;
  pending: boolean;
  onSave: (x: PublicPortInput) => void;
}) {
  const owner = ownerOf(path);
  const base = useBaseDomain();
  const proto = r.protocol === "udp" ? "udp" : "tcp";
  const [allow, setAllow] = useState(r.allow.join(", "));
  const [mode, setMode] = useState<"auto" | "chosen">(r.portMode ?? "auto");
  const [port, setPort] = useState(
    String(r.portMode === "chosen" ? r.publicPort : r.container),
  );
  const num = Number(port);
  const check = usePortCheck(owner?.project ?? "", proto, num, owner && {
    environment: owner.environment,
    service: owner.service,
  });
  const list = allow
    .split(/[\s,]+/)
    .map((x) => x.trim())
    .filter(Boolean);
  const changed = list.join(",") !== r.allow.join(",");
  const portChanged =
    mode === "chosen" ? num !== r.publicPort || r.portMode !== "chosen" : r.portMode === "chosen";
  const restartNote =
    "The Traefik replicas of the project's load balancer restart to listen on it, so HTTP traffic there pauses for a moment.";
  const toggle = async (on: boolean) => {
    const ok = await confirmDialog({
      title: on
        ? `Open a public ${r.protocol.toUpperCase()} port for ${r.port}?`
        : `Close the public port ${r.publicPort}?`,
      message: on
        ? `A port from the public range is assigned on the project's load balancer, and the host firewalls open it. ${restartNote}`
        : "Clients can no longer reach the port from outside. The Traefik replicas restart, so HTTP traffic pauses for a moment.",
      confirmLabel: on ? "Open port" : "Close port",
      tone: on ? "default" : "danger",
    });
    if (ok) onSave({ public: on });
  };
  const savePort = async () => {
    const ok = await confirmDialog({
      title:
        mode === "chosen"
          ? `Use public port ${num} for ${r.port}?`
          : `Go back to an automatic port for ${r.port}?`,
      message: `Clients then connect on the new port; the old one closes. ${restartNote}`,
      confirmLabel: "Change port",
    });
    if (ok) onSave({ publicPort: mode === "chosen" ? num : 0 });
  };
  return (
    <div className="flex flex-col gap-2 p-3">
      <PortHeading r={r} />
      <Toggle
        checked={r.public}
        disabled={pending}
        onChange={(v) => void toggle(v)}
        label="Public port"
        hint={
          r.public && r.address ? (
            <span>
              Clients connect to{" "}
              <span className="text-fg font-mono break-all">{r.address}</span>
              {r.protocol === "udp" && " (UDP)"}
              {r.portMode === "chosen" ? " (chosen)" : " (automatic)"}.
            </span>
          ) : (
            "Off: reached only by other services, at the service's private address."
          )
        }
      />
      {r.public && (
        <>
          <div className="flex flex-wrap items-end gap-1.5">
            <ChoiceField label="Port number">
              <Segmented
                label="Port number"
                value={mode}
                onChange={setMode}
                options={[
                  { value: "auto", label: "Automatic" },
                  { value: "chosen", label: "Choose" },
                ]}
              />
            </ChoiceField>
            {mode === "chosen" && (
              <Field
                label="Public port"
                hint={<PortCheckHint check={check} port={num} />}
              >
                <Input
                  value={port}
                  onChange={(e) => setPort(e.target.value.replace(/\D/g, ""))}
                  inputMode="numeric"
                  className="w-28 font-mono"
                />
              </Field>
            )}
            <Button
              disabled={
                !portChanged ||
                pending ||
                (mode === "chosen" && !portUsable(check.data, num))
              }
              onClick={() => void savePort()}
            >
              Save port
            </Button>
          </div>
          {r.protocol === "tcp" && (
            <div className="flex flex-col gap-1.5">
              <Toggle
                checked={!!r.proxyProtocol}
                disabled={pending}
                onChange={(v) => onSave({ proxyProtocol: v })}
                label="Real client IP (PROXY protocol)"
                hint="The load balancer sends the client's address first, so the app sees it instead of the load balancer's. The app must support PROXY protocol (Postfix, Dovecot, nginx, HAProxy…), or every connection fails."
              />
              <Toggle
                checked={r.tls === "terminate"}
                disabled={pending || (!base && r.tls !== "terminate")}
                onChange={(v) => onSave({ tls: v ? "terminate" : "none" })}
                label="TLS at the load balancer"
                hint={
                  base
                    ? "The load balancer handles TLS with the platform's certificate and sends plain TCP to the app, for ports like 465, 993 or 8883. Only TLS connections are accepted then. Leave it off for STARTTLS ports (25, 587, 143)."
                    : "Needs the platform's base domain for its certificate (Settings → Domain)."
                }
              />
            </div>
          )}
          <div className="flex flex-wrap items-end gap-1.5">
            <Field
              label="Allowed clients"
              hint="Addresses or CIDRs, comma separated. Empty: anyone. Enforced by the host firewall."
            >
              <Input
                value={allow}
                onChange={(e) => setAllow(e.target.value)}
                placeholder="203.0.113.0/24, 198.51.100.7"
                className="w-80 max-w-full font-mono"
                spellCheck={false}
              />
            </Field>
            <Button
              disabled={!changed || pending}
              onClick={() => onSave({ allow: list })}
            >
              Save
            </Button>
          </div>
        </>
      )}
    </div>
  );
}

export function NetworkingTab({
  path,
  spec,
  endpoints = [],
}: {
  path: string;
  spec: Spec;
  endpoints?: string[];
}) {
  const httpPorts = (spec.ports ?? [])
    .filter((p) => (p.protocol ?? "http") === "http")
    .map((p, i) => p.name ?? (i === 0 ? "http" : String(p.container)));
  return (
    <div className={cn("flex flex-col", gap)}>
      {spec.network === "host" ? (
        <Panel title="Reached at">
          {endpoints.length ? (
            <ul className="flex flex-col gap-0.5">
              {endpoints.map((e) => (
                <li key={e} className="font-mono text-xs break-all">
                  {e}
                </li>
              ))}
            </ul>
          ) : (
            <p className="text-muted text-xs">
              Addresses appear once a task is running.
            </p>
          )}
        </Panel>
      ) : (
        <>
          <AddressesPanel path={path} />
          <DomainsPanel path={path} httpPorts={httpPorts} />
        </>
      )}
      <PortsPanel
        key={JSON.stringify([spec.network, spec.ports, spec.health])}
        path={path}
        spec={spec}
      />
    </div>
  );
}
