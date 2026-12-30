import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "@/lib/api";
import { controllersQuery, type Controller, type Controllers } from "@/lib/controllers";
import { useNodes } from "@/lib/nodes";
import { PageHeader } from "@/ui/PageHeader";
import { Panel } from "@/ui/Panel";
import { CopyBox } from "@/ui/CopyBox";
import { confirmAction, confirmDialog } from "@/ui/dialogs";
import { ChoiceCards } from "@/ui/choice";
import { SearchSelect } from "@/ui/select";
import { Alert, Button, StatusBadge } from "@/ui/controls";
import { cn, stack } from "@/ui/cn";

type Role = "standby" | "witness";

interface Added {
  node: string;
  role: Role;
  warnings: string[];
  command: string;
}

const roleLabel = { leader: "Leader", standby: "Standby", witness: "Witness" } as const;

function copyState(c: Controller) {
  if (c.role !== "standby") return null;
  if (!c.copy) return <StatusBadge tone="warn">no copy yet</StatusBadge>;
  if (c.behindBytes === 0) return <StatusBadge tone="ok">up to date</StatusBadge>;
  return <StatusBadge tone="info">{`${Math.ceil(c.behindBytes / 1024)} KiB behind`}</StatusBadge>;
}

/** Standby controllers that take over when the leader dies (Phase 30d). */
export function ControllersPage() {
  const queries = useQueryClient();
  const { data, error } = useQuery(controllersQuery);
  const { data: nodes = [] } = useNodes();
  const [node, setNode] = useState("");
  const [role, setRole] = useState<Role>("standby");
  const refresh = () => queries.invalidateQueries({ queryKey: controllersQuery.queryKey });
  const add = useMutation({
    mutationFn: () => api<Added>("POST", "/controllers", { node, role }),
    onSuccess: () => {
      setNode("");
      refresh();
    },
  });
  const remove = useMutation({ mutationFn: (name: string) => api("DELETE", `/controllers/${encodeURIComponent(name)}`), onSuccess: refresh });
  const handOver = useMutation({
    mutationFn: (name: string) => api("POST", `/controllers/${encodeURIComponent(name)}/hand-over`),
    onSuccess: refresh,
  });
  const list: Controllers["controllers"] = data?.controllers ?? [];
  const free = nodes.filter((n) => n.status === "ready" && !list.some((c) => c.node === n.name));
  const added = add.data;

  const askAdd = async () => {
    const ok =
      role === "witness" ||
      (await confirmDialog({
        title: `Make ${node} a standby controller?`,
        message: `${node} will hold every secret of this cluster: the master key, the certificate authority and the database. Choose a server you trust as much as this one.`,
        confirmLabel: "Make it a standby",
      }));
    if (ok) add.mutate();
  };
  const askRemove = async (c: Controller) => {
    const secrets = c.role === "standby" ? " It keeps its copy of the secrets: stop its controller service and delete /var/lib/syncloud there." : "";
    if (await confirmAction(`Remove ${c.node} as a controller? It stays in the cluster as a server.${secrets}`)) remove.mutate(c.node);
  };
  const askHandOver = async (c: Controller) => {
    if (
      await confirmDialog({
        title: `Hand over to ${c.node}?`,
        message: "It becomes the leader and this one a standby. The dashboard is away for a few seconds; services keep running.",
        confirmLabel: "Hand over",
      })
    )
      handOver.mutate(c.node);
  };

  return (
    <div className={cn("flex flex-col", stack)}>
      <PageHeader
        title="Controllers"
        status={data && <StatusBadge tone={data.automatic ? "ok" : "neutral"}>{data.automatic ? "automatic failover" : "no automatic failover"}</StatusBadge>}
      />
      {error && <Alert>{error.message}</Alert>}
      {add.error && <Alert>{add.error.message}</Alert>}
      {remove.error && <Alert>{remove.error.message}</Alert>}
      {handOver.error && <Alert>{handOver.error.message}</Alert>}
      {!!data?.missing.length && (
        <Alert tone="warn">
          <ul className="flex flex-col gap-0.5">
            {data.missing.map((m) => (
              <li key={m}>{m}</li>
            ))}
          </ul>
        </Alert>
      )}
      {data?.notes.map((n) => (
        <Alert key={n} tone="info">
          {n}
        </Alert>
      ))}
      <Panel title="Controllers" description="The leader runs the cluster. A standby holds a live copy and can take over; a witness only votes.">
        <ul className="flex flex-col gap-1.5">
          {list.map((c) => (
            <li key={c.node} className="border-line flex flex-wrap items-center gap-x-3 gap-y-1.5 rounded-sm border px-2 py-1.5">
              <span className="min-w-0 truncate font-mono text-xs">{c.node}</span>
              <StatusBadge tone={c.role === "leader" ? "ok" : "neutral"}>{roleLabel[c.role]}</StatusBadge>
              <span className="text-muted text-xs">{c.zone || "zone unknown"}</span>
              {!c.connected && <StatusBadge tone="bad">offline</StatusBadge>}
              {copyState(c)}
              {c.historySince && (
                <span className="text-muted text-xs">metrics and logs since {new Date(c.historySince).toLocaleString()}</span>
              )}
              {c.role !== "leader" && (
                <span className="ml-auto flex gap-1.5">
                  {c.role === "standby" && (
                    <Button onClick={() => askHandOver(c)} disabled={!c.copy || handOver.isPending}>
                      Hand over
                    </Button>
                  )}
                  <Button variant="danger" onClick={() => askRemove(c)} disabled={remove.isPending}>
                    Remove
                  </Button>
                </span>
              )}
            </li>
          ))}
        </ul>
      </Panel>
      <Panel title="Add a controller">
        <div className="flex max-w-3xl flex-col gap-2">
          <SearchSelect
            value={node}
            onChange={setNode}
            placeholder={free.length ? "Choose a server…" : "No other ready server: add one under Compute → Nodes"}
            options={free.map((n) => ({ value: n.name, label: n.name }))}
            disabled={!free.length}
          />
          <ChoiceCards<Role>
            label="Role"
            value={role}
            onChange={setRole}
            options={[
              { value: "standby", title: "Standby", description: "Holds a copy of everything, secrets included, and can lead." },
              { value: "witness", title: "Witness", description: "Only votes, so that a majority exists. Holds no secrets." },
            ]}
          />
          <div>
            <Button variant="primary" onClick={askAdd} disabled={!node || add.isPending}>
              Add
            </Button>
          </div>
        </div>
      </Panel>
      {added && (
        <Panel title={`${added.node} is now a ${added.role}`}>
          <div className="flex flex-col gap-2">
            {added.warnings.map((w) => (
              <Alert key={w} tone="warn">
                {w}
              </Alert>
            ))}
            {added.command && (
              <>
                <p className="text-muted text-xs">Run this on {added.node}. Until then it holds no copy and cannot lead.</p>
                <CopyBox value={added.command} wrap />
              </>
            )}
          </div>
        </Panel>
      )}
    </div>
  );
}
