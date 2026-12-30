import { useState, type ReactNode } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Plus, Trash2 } from "lucide-react";
import { api, ApiError } from "@/lib/api";
import { useProjects } from "@/lib/workloads";
import { Alert, Button, Field, IconButton } from "@/ui/controls";
import { Dialog } from "@/ui/Dialog";
import { confirmAction } from "@/ui/dialogs";
import { Panel } from "@/ui/Panel";
import { Select } from "@/ui/select";

/* What is linked to a load balancer so that it follows the health of its
   servers: floating IPs, and a provider's own load balancers. */

interface Provider {
  id: string;
  name: string;
  type: string;
}

/** A linked object, as listed. */
interface Link {
  id: string;
  provider: string;
  project: string;
  error?: string;
  ip?: string;
  holder?: string;
  movedAt?: string;
  name?: string;
  ips?: string[];
}

/** Something at a provider that can be linked. */
interface Candidate {
  id: string;
  ip?: string;
  name: string;
  scope?: string;
  linked: boolean;
}

interface Kind {
  title: string;
  add: string;
  /** API collection of the links, and of a provider's candidates. */
  links: string;
  candidates: string;
  /** Field of the link request naming the candidate. */
  field: "address" | "balancer";
  noun: string;
  dialog: string;
  description: string;
  empty: string;
  usable: (providerType: string) => boolean;
  label: (l: Link) => string;
  detail: (l: Link) => string;
  option: (c: Candidate) => string;
  unlink: (name: string) => string;
}

const floating: Kind = {
  title: "Floating IPs",
  add: "Link address",
  links: "floating-ips",
  candidates: "addresses",
  field: "address",
  noun: "address",
  dialog: "Link a floating IP",
  description:
    "SynCloud never creates or deletes addresses; make it at the provider first.",
  empty:
    "No address linked. A linked address moves to another load balancer server when its holder stops answering.",
  usable: () => true,
  label: (l) => l.ip ?? "",
  detail: (l) =>
    (l.holder ? `on ${l.holder}` : "holder not known yet") +
    (l.movedAt ? ` · moved ${new Date(l.movedAt).toLocaleString()}` : ""),
  option: (c) => `${c.ip}${c.name ? ` (${c.name})` : ""} · ${c.scope}`,
  unlink: (ip) =>
    `Unlink ${ip}? It stays on its server and is no longer moved.`,
};

const balancers: Kind = {
  title: "Provider load balancers",
  add: "Link load balancer",
  links: "provider-balancers",
  candidates: "load-balancers",
  field: "balancer",
  noun: "load balancer",
  dialog: "Link a provider's load balancer",
  description:
    "Its servers are kept equal to your healthy load balancer servers. Other targets stay. SynCloud never creates or deletes it.",
  empty:
    "None linked. A linked Hetzner or DigitalOcean load balancer only keeps healthy servers as targets.",
  usable: (t) => t === "hetzner" || t === "digitalocean",
  label: (l) => l.name ?? "",
  detail: (l) => (l.ips?.length ? l.ips.join(" · ") : "not read yet"),
  option: (c) => c.name,
  unlink: (name) => `Unlink ${name}? Its targets stay as they are.`,
};

const errText = (e: unknown) => (e instanceof ApiError ? e.message : "Failed");

export function FloatingIpsPanel({ providers }: { providers: Provider[] }) {
  return <LinkedPanel kind={floating} providers={providers} />;
}

export function ProviderBalancersPanel({
  providers,
}: {
  providers: Provider[];
}) {
  return <LinkedPanel kind={balancers} providers={providers} />;
}

function LinkedPanel({
  kind,
  providers: all,
}: {
  kind: Kind;
  providers: Provider[];
}): ReactNode {
  const providers = all.filter((p) => kind.usable(p.type));
  const qc = useQueryClient();
  const { data: links = [], error } = useQuery({
    queryKey: [kind.links],
    queryFn: async () =>
      (await api<{ items: Link[] }>("GET", `/${kind.links}`)).items,
    refetchInterval: 10_000,
  });
  const [open, setOpen] = useState(false);
  const del = useMutation({
    mutationFn: (id: string) => api("DELETE", `/${kind.links}/${id}`),
    onSuccess: () => qc.invalidateQueries({ queryKey: [kind.links] }),
  });
  if (providers.length === 0 && links.length === 0) return null;
  return (
    <Panel
      title={kind.title}
      actions={
        <Button onClick={() => setOpen(true)}>
          <Plus className="size-3.5" /> {kind.add}
        </Button>
      }
    >
      <div className="flex flex-col gap-2 text-xs">
        {links.length === 0 && <span className="text-faint">{kind.empty}</span>}
        {links.length > 0 && (
          <div className="divide-line border-line divide-y border-b">
            {links.map((l) => (
              <div
                key={l.id}
                className="flex min-w-0 flex-wrap items-center gap-x-2 py-1"
              >
                <span className="font-mono font-medium">{kind.label(l)}</span>
                <span className="text-muted">{l.provider}</span>
                <span className="text-muted">
                  {l.project ? `project ${l.project}` : "shared load balancer"}
                </span>
                <span className="text-faint min-w-0 flex-1 truncate">
                  {kind.detail(l)}
                </span>
                <IconButton
                  label="Unlink"
                  onClick={async () =>
                    (await confirmAction(kind.unlink(kind.label(l)))) &&
                    del.mutate(l.id)
                  }
                >
                  <Trash2 className="size-3.5" />
                </IconButton>
                {l.error && <span className="text-bad w-full">{l.error}</span>}
              </div>
            ))}
          </div>
        )}
        {(error || del.error) && <Alert>{errText(error ?? del.error)}</Alert>}
      </div>
      {open && (
        <LinkDialog
          kind={kind}
          providers={providers}
          onClose={() => setOpen(false)}
        />
      )}
    </Panel>
  );
}

function LinkDialog({
  kind,
  providers,
  onClose,
}: {
  kind: Kind;
  providers: Provider[];
  onClose: () => void;
}) {
  const qc = useQueryClient();
  const { data: projects = [] } = useProjects();
  const [provider, setProvider] = useState(providers[0]?.id ?? "");
  const [chosen, setChosen] = useState("");
  const [project, setProject] = useState("");
  const candidates = useQuery({
    queryKey: ["cloud-providers", provider, kind.candidates],
    queryFn: async () =>
      (
        await api<{ items: Candidate[] }>(
          "GET",
          `/cloud-providers/${provider}/${kind.candidates}`,
        )
      ).items,
    enabled: !!provider,
    retry: false,
  });
  const free = (candidates.data ?? []).filter((c) => !c.linked);
  const link = useMutation({
    mutationFn: () =>
      api("POST", `/${kind.links}`, {
        provider,
        [kind.field]: chosen,
        project,
      }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: [kind.links] });
      onClose();
    },
  });
  return (
    <Dialog
      open
      onClose={onClose}
      title={kind.dialog}
      description={kind.description}
      footer={
        <Button
          variant="primary"
          disabled={!chosen || link.isPending}
          onClick={() => link.mutate()}
        >
          Link
        </Button>
      }
    >
      <div className="flex flex-col gap-3 text-xs">
        <Field label="Provider">
          <Select
            value={provider}
            onChange={(v) => {
              setProvider(v);
              setChosen("");
            }}
            className="w-full"
          >
            {providers.map((p) => (
              <option key={p.id} value={p.id}>
                {p.name} ({p.type})
              </option>
            ))}
          </Select>
        </Field>
        <Field
          label={kind.noun.charAt(0).toUpperCase() + kind.noun.slice(1)}
          hint={
            candidates.isFetching
              ? "asking the provider…"
              : free.length === 0
                ? "none that is not linked already"
                : undefined
          }
        >
          <Select value={chosen} onChange={setChosen} className="w-full">
            <option value="">choose one</option>
            {free.map((c) => (
              <option key={c.id} value={c.id}>
                {kind.option(c)}
              </option>
            ))}
          </Select>
        </Field>
        <Field label="Load balancer servers">
          <Select value={project} onChange={setProject} className="w-full">
            <option value="">shared (controller and edge pools)</option>
            {projects
              .filter((p) => p.ingressNodes?.length)
              .map((p) => (
                <option key={p.id} value={p.name}>
                  project {p.name}
                </option>
              ))}
          </Select>
        </Field>
        {(candidates.error || link.error) && (
          <Alert>{errText(candidates.error ?? link.error)}</Alert>
        )}
      </div>
    </Dialog>
  );
}
