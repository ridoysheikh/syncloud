import { useState, type FormEvent } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowRight, CornerUpRight, Globe, Plus, ShieldCheck, Sparkles, Trash2 } from "lucide-react";
import { api, ApiError } from "@/lib/api";
import { Panel } from "@/ui/Panel";
import { DataTable } from "@/ui/DataTable";
import { EmptyState } from "@/ui/EmptyState";
import {
  Alert,
  Button,
  Field,
  IconButton,
  Input,
  StatusBadge,
  Toggle,
} from "@/ui/controls";
import { ChoiceField, Segmented } from "@/ui/choice";
import { confirmAction } from "@/ui/dialogs";
import { Select } from "@/ui/select";
import { DomainPicker } from "@/modules/domains/DomainPicker";
import { useHostnames } from "@/modules/suggest";
import { Combobox } from "@/ui/select";

interface DomainCheck {
  host: string;
  expected: string;
  /** Every IP the host must resolve to (the project's load balancers). */
  targets: string[];
  missing: string[];
  addresses: string[];
  ready: boolean;
  partial: boolean;
  record: string;
}

interface ServiceDomain {
  id: string;
  host: string;
  /** A path prefix ("" = the whole host). */
  path: string;
  port: string;
  stripPrefix: boolean;
  /** Answers with a 301 to this host instead of routing. */
  redirectTo: string;
  createdAt: string;
  dns: DomainCheck;
  /** A *.name host: one label. */
  wildcard?: boolean;
  /** How the host gets its certificate. */
  certificate?: { state: "covered" | "issuing" | "automatic" | "needs_certificate"; note: string };
}

const emptyText =
  "Point your own domain, or a path of it, at this service. Several services can share a domain by path. HTTPS certificates are issued automatically once DNS is in place.";

/** Custom domains of a service with live DNS status. */
export function DomainsPanel({
  path,
  httpPorts,
  only,
  redirects,
}: {
  path: string;
  httpPorts: string[];
  /** Show and add the domains of this port alone (inside its row). */
  only?: string;
  /** With only: list the redirects, which belong to no port, here too. */
  redirects?: boolean;
}) {
  const qc = useQueryClient();
  const key = ["domains", path];
  const { data = [], isLoading } = useQuery({
    queryKey: key,
    queryFn: async () =>
      (await api<{ items: ServiceDomain[] }>("GET", `${path}/domains`)).items,
    refetchInterval: (q) =>
      q.state.data?.some((d) => !d.dns.ready) ? 10_000 : false,
  });
  const project = path.split("/")[2] ?? "";
  // The form opens on request: a service that has a domain does not start
  // on a new one, and no domain is chosen until the person chooses.
  const [adding, setAdding] = useState(false);
  const [host, setHost] = useState("");
  const [port, setPort] = useState(only ?? "");
  const rows = only
    ? data.filter((d) => d.port === only || (redirects && !!d.redirectTo))
    : data;
  const [mode, setMode] = useState<"route" | "redirect">("route");
  const [prefix, setPrefix] = useState("");
  const [strip, setStrip] = useState(false);
  const [redirectTo, setRedirectTo] = useState("");
  const hosts = useHostnames();
  const add = useMutation({
    mutationFn: () =>
      api(
        "POST",
        `${path}/domains`,
        mode === "redirect"
          ? { host, redirectTo }
          : { host, port, path: prefix, stripPrefix: strip && !!prefix },
      ),
    onSuccess: () => {
      setAdding(false);
      setHost("");
      setPrefix("");
      setStrip(false);
      setRedirectTo("");
      qc.invalidateQueries({ queryKey: key });
      qc.invalidateQueries({ queryKey: ["services"] });
    },
  });
  const remove = useMutation({
    mutationFn: (id: string) =>
      api("DELETE", `${path}/domains/${encodeURIComponent(id)}`),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: key });
      qc.invalidateQueries({ queryKey: ["services"] });
    },
  });
  const ready =
    host.trim() &&
    (mode === "route"
      ? !prefix || prefix.startsWith("/")
      : !!redirectTo.trim());
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (ready) add.mutate();
  };
  if (httpPorts.length === 0) return null;

  return (
    <Panel title="Custom domains">
      <div className="flex min-w-0 flex-col gap-2.5">
        {/* Inside a port's row an empty list is one line, not a whole page. */}
        {only && rows.length === 0 ? (
          !isLoading && (
            <div className="flex flex-col gap-0.5 text-xs">
              <span className="text-fg font-medium">No custom domains</span>
              <span className="text-faint">{emptyText}</span>
            </div>
          )
        ) : (
          <DataTable
            rows={rows}
            rowKey={(d) => d.id}
            empty={
              !isLoading && (
                <EmptyState icon={Globe} title="No custom domains">
                  {emptyText}
                </EmptyState>
              )
            }
            columns={[
              {
                header: "Domain",
                cell: (d) => (
                  <span className="inline-flex items-center gap-1 font-mono break-all">
                    {d.wildcard && <Sparkles className="text-accent size-3 shrink-0" aria-label="wildcard" />}
                    {d.host}
                    {d.path}
                  </span>
                ),
              },
              {
                header: "Target",
                cell: (d) => (
                  <span className="text-muted whitespace-nowrap">
                    {d.redirectTo ? (
                      <>
                        redirects to{" "}
                        <span className="text-fg font-mono">{d.redirectTo}</span>
                      </>
                    ) : (
                      <>
                        port {d.port}
                        {d.stripPrefix && ", prefix stripped"}
                      </>
                    )}
                  </span>
                ),
              },
              {
                header: "Certificate",
                cell: (d) =>
                  d.certificate ? (
                    <span title={d.certificate.note} className="inline-flex items-center gap-1">
                      <ShieldCheck className={d.certificate.state === "covered" ? "text-ok size-3.5" : "text-muted size-3.5"} />
                      <span className="max-w-[16rem] truncate">{d.certificate.state === "covered" ? "valid" : d.certificate.state === "needs_certificate" ? "needs a wildcard certificate" : "automatic"}</span>
                    </span>
                  ) : null,
              },
              {
                header: "DNS",
                className: "w-full",
                cell: (d) =>
                  d.dns.ready ? (
                    <StatusBadge tone="ok">points here</StatusBadge>
                  ) : (
                    <div className="flex flex-col gap-0.5 py-1">
                      <StatusBadge tone="warn">
                        {d.dns.partial
                          ? `missing ${d.dns.missing.join(", ")}`
                          : "waiting for DNS"}
                      </StatusBadge>
                      <span className="text-muted">
                        Create{" "}
                        <code className="text-fg font-mono break-all whitespace-pre-line">
                          {d.dns.record || `A record → this server`}
                        </code>
                        {d.dns.addresses.length > 0 && (
                          <> (now resolves to {d.dns.addresses.join(", ")})</>
                        )}
                      </span>
                    </div>
                  ),
              },
              {
                header: "",
                cell: (d) => (
                  <IconButton
                    label="Remove domain"
                    onClick={async () =>
                      (await confirmAction(`Stop routing ${d.host}${d.path}?`)) &&
                      remove.mutate(d.id)
                    }
                  >
                    <Trash2 className="size-3.5" />
                  </IconButton>
                ),
              },
            ]}
          />
        )}
        {adding ? (
          <div className="flex flex-col gap-2">
                    <form onSubmit={submit} className="flex flex-wrap items-end gap-2">
          <div className="w-full">
            <DomainPicker project={project} value={host} onChange={setHost} />
          </div>
          <ChoiceField label="Action">
            <Segmented
              label="Action"
              value={mode}
              onChange={setMode}
              options={[
                { value: "route", label: "Route here", icon: ArrowRight },
                { value: "redirect", label: "Redirect", icon: CornerUpRight },
              ]}
            />
          </ChoiceField>
          {mode === "route" ? (
            <>
              <Field label="Path prefix (optional)">
                <Input
                  value={prefix}
                  onChange={(e) => setPrefix(e.target.value)}
                  placeholder="/api"
                  className="w-36 font-mono"
                  spellCheck={false}
                />
              </Field>
              {!only && httpPorts.length > 1 && (
                <Field label="Port">
                  <Select
                    value={port}
                    onChange={setPort}
                  >
                    {httpPorts.map((p) => (
                      <option key={p} value={p}>
                        {p}
                      </option>
                    ))}
                  </Select>
                </Field>
              )}
              {prefix && (
                <span className="flex h-8 items-center">
                  <Toggle
                    checked={strip}
                    onChange={setStrip}
                    label="Strip the prefix"
                  />
                </span>
              )}
            </>
          ) : (
            <Field label="Redirect to">
              <Combobox
                suggestions={hosts}
                value={redirectTo}
                onChange={setRedirectTo}
                placeholder="example.com"
                className="w-56 font-mono"
                spellCheck={false}
              />
            </Field>
          )}
          <Button
            type="submit"
            variant="primary"
            disabled={add.isPending || !ready}
          >
            Add domain
          </Button>
          <Button type="button" variant="ghost" onClick={() => setAdding(false)}>
            Cancel
          </Button>
        </form>
        {add.error && (
          <Alert>
            {add.error instanceof ApiError
              ? add.error.message
              : "Could not add the domain"}
          </Alert>
        )}

          </div>
        ) : (
          <div>
            <Button onClick={() => setAdding(true)}>
              <Plus className="size-3.5" /> {rows.length > 0 ? "Add another domain" : "Add a domain"}
            </Button>
          </div>
        )}
      </div>
    </Panel>
  );
}

/** The domains a new port will take once it is saved: chosen one at a time, as
    on a saved port, and listed with a way to take each back. */
export function PendingDomains({
  project,
  value,
  onChange,
}: {
  project: string;
  value: string[];
  onChange: (v: string[]) => void;
}) {
  const [adding, setAdding] = useState(false);
  const [host, setHost] = useState("");
  const add = () => {
    if (host && !value.includes(host)) onChange([...value, host]);
    setHost("");
    setAdding(false);
  };
  return (
    <div className="flex min-w-0 flex-col gap-2">
      {value.length > 0 && (
        <ul className="flex flex-col gap-1">
          {value.map((d) => (
            <li key={d} className="flex items-center gap-1 text-xs">
              <Globe className="text-muted size-3.5 shrink-0" />
              <span className="text-fg font-mono break-all">{d}</span>
              <span className="text-faint">added when the service is created</span>
              <IconButton label={`Remove ${d}`} onClick={() => onChange(value.filter((x) => x !== d))}>
                <Trash2 className="size-3.5" />
              </IconButton>
            </li>
          ))}
        </ul>
      )}
      {adding ? (
        <div className="flex flex-col gap-2">
          <DomainPicker project={project} value={host} onChange={setHost} />
          <div className="flex gap-1.5">
            <Button variant="primary" disabled={!host || value.includes(host)} onClick={add}>
              Add domain
            </Button>
            <Button variant="ghost" onClick={() => (setHost(""), setAdding(false))}>
              Cancel
            </Button>
          </div>
        </div>
      ) : (
        <div>
          <Button onClick={() => setAdding(true)}>
            <Plus className="size-3.5" /> {value.length > 0 ? "Add another domain" : "Add a domain"}
          </Button>
        </div>
      )}
    </div>
  );
}
