import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { api, ApiError } from "@/lib/api";
import { PageHeader } from "@/ui/PageHeader";
import { Panel } from "@/ui/Panel";
import { CopyBox } from "@/ui/CopyBox";
import { DataTable } from "@/ui/DataTable";
import { confirmAction } from "@/ui/dialogs";
import { Alert, Button, StatusBadge } from "@/ui/controls";
import { cn, stack } from "@/ui/cn";
import { requestTone, when, type AgentConnection, type AgentRequest } from "./lib";

/** The agents connected over MCP and what they asked for. */
export function AgentsPage() {
  const qc = useQueryClient();
  const connections = useQuery({
    queryKey: ["mcp", "connections"],
    queryFn: () => api<{ items: AgentConnection[]; url: string }>("GET", "/mcp/connections"),
    refetchInterval: 10_000,
  });
  const requests = useQuery({
    queryKey: ["mcp", "requests"],
    queryFn: () => api<{ items: AgentRequest[] }>("GET", "/mcp/requests"),
    refetchInterval: 5_000,
  });
  const act = useMutation({
    mutationFn: (path: string) => api("DELETE", path),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["mcp"] }),
  });
  const url = connections.data?.url ?? "";
  const failure = connections.error ?? requests.error ?? act.error;

  return (
    <div className={cn("flex flex-col", stack)}>
      <PageHeader crumbs={["API & CLI"]} title="Connected agents" />
      <Panel title="Connect one" description="The agent opens this dashboard for you to allow it. No token to copy.">
        <div className="flex flex-col gap-2 text-xs">
          <span className="text-muted">Claude Code:</span>
          <CopyBox wrap value={`claude mcp add --transport http syncloud ${url}`} />
          <span className="text-muted">Any other MCP client, as a remote (HTTP) server:</span>
          <CopyBox value={url} />
        </div>
      </Panel>
      <Panel title="Agents">
        <DataTable
          rows={connections.data?.items ?? []}
          rowKey={(c) => c.id}
          empty={<p className="text-faint py-2 text-xs">No agent is connected.</p>}
          columns={[
            { header: "Agent", cell: (c) => c.client },
            { header: "Can reach", cell: (c) => (c.projects?.length ? c.projects.join(", ") : "everything you can") },
            { header: "Logs", cell: (c) => (c.logs ? "yes" : "no") },
            { header: "Last used", cell: (c) => `${when(c.lastUsedAt)} from ${c.lastIp}` },
            {
              header: "Changes",
              cell: (c) =>
                c.windowUntil ? (
                  <span className="flex items-center gap-1.5">
                    <StatusBadge tone="warn">no asking until {new Date(c.windowUntil).toLocaleTimeString()}</StatusBadge>
                    <Button onClick={() => act.mutate(`/mcp/connections/${c.id}/window`)}>End now</Button>
                  </span>
                ) : (
                  "asked first"
                ),
            },
            {
              header: "",
              className: "text-right",
              cell: (c) => (
                <Button
                  variant="danger"
                  onClick={async () => {
                    if (await confirmAction(`Disconnect ${c.client}? It has to be allowed again to come back.`, { confirmLabel: "Disconnect" }))
                      act.mutate(`/mcp/connections/${c.id}`);
                  }}
                >
                  Disconnect
                </Button>
              ),
            },
          ]}
        />
      </Panel>
      <Panel title="Changes they asked for" description="The last day.">
        <DataTable
          rows={requests.data?.items ?? []}
          rowKey={(r) => r.id}
          empty={<p className="text-faint py-2 text-xs">Nothing yet.</p>}
          columns={[
            {
              header: "Change",
              cell: (r) => (
                <Link to={`/approve/${r.id}` as string} title={r.summary} className="text-accent block max-w-56 truncate hover:underline md:max-w-xl">
                  {r.summary}
                </Link>
              ),
            },
            { header: "Agent", cell: (r) => r.client || "disconnected" },
            { header: "Status", cell: (r) => <StatusBadge tone={requestTone[r.status]}>{r.status}</StatusBadge> },
            { header: "Asked", cell: (r) => when(r.createdAt) },
          ]}
        />
      </Panel>
      {failure && <Alert>{failure instanceof ApiError ? failure.message : "Could not reach the controller."}</Alert>}
    </div>
  );
}
