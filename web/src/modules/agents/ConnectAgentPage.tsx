import { useState } from "react";
import { useMutation, useQuery } from "@tanstack/react-query";
import { api, ApiError } from "@/lib/api";
import { useProjects } from "@/lib/workloads";
import { PageHeader } from "@/ui/PageHeader";
import { Panel } from "@/ui/Panel";
import { ChipSelect, Segmented } from "@/ui/choice";
import { Alert, Button, Toggle } from "@/ui/controls";
import { cn, stack } from "@/ui/cn";

/** Where an agent's client sends the person to allow it. */
export function ConnectAgentPage() {
  const query = new URLSearchParams(window.location.search);
  const request = {
    clientId: query.get("client_id") ?? "",
    redirectUri: query.get("redirect_uri") ?? "",
    responseType: query.get("response_type") ?? "",
    codeChallenge: query.get("code_challenge") ?? "",
    codeChallengeMethod: query.get("code_challenge_method") ?? "",
    state: query.get("state") ?? "",
    resource: query.get("resource") ?? "",
  };
  const client = useQuery({
    queryKey: ["mcp", "authorize", window.location.search],
    queryFn: () => api<{ client: string; clientHost: string; redirectUri: string }>("GET", `/mcp/authorize${window.location.search}`),
    retry: false,
  });
  const { data: projects = [] } = useProjects();
  const [scope, setScope] = useState<"all" | "some">("all");
  const [chosen, setChosen] = useState<string[]>([]);
  const [logs, setLogs] = useState(true);
  const answer = useMutation({
    mutationFn: (deny: boolean) =>
      api<{ redirectUrl: string }>("POST", "/mcp/authorize", { ...request, deny, logs, projects: scope === "some" ? chosen : [] }),
    onSuccess: ({ redirectUrl }) => window.location.assign(redirectUrl),
  });
  const failure = client.error ?? answer.error;

  return (
    <div className={cn("flex max-w-2xl flex-col", stack)}>
      <PageHeader crumbs={["API & CLI"]} title="Connect an agent" />
      {client.data && (
        <Panel title={client.data.client}>
          <div className="flex flex-col gap-3 text-xs">
            <p className="text-muted">
              It will act as you.{" "}
              {client.data.clientHost
                ? `Published by ${client.data.clientHost}.`
                : "The client chose this name itself, so only allow one you just started."}
            </p>
            <p className="text-muted">
              It can read status, metrics and settings, and ask for changes that you approve here. It never sees variable values, credentials or
              data.
            </p>
            <div className="flex flex-col gap-1.5">
              <Segmented
                label="Projects"
                value={scope}
                onChange={setScope}
                options={[
                  { value: "all", label: "Everything I can use" },
                  { value: "some", label: "Only some projects" },
                ]}
              />
              {scope === "some" && (
                <ChipSelect
                  label="Projects"
                  value={chosen}
                  onChange={setChosen}
                  options={projects.map((p) => ({ value: p.name, label: p.name }))}
                  empty="There are no projects yet."
                />
              )}
            </div>
            <Toggle checked={logs} onChange={setLogs} label="Can read logs" hint="Logs can contain whatever your applications print." />
            <p className="text-faint break-all">
              Afterwards the browser returns to <span className="font-mono">{client.data.redirectUri}</span>
            </p>
            {answer.isSuccess ? (
              <p className="text-ok">Done. You can close this page.</p>
            ) : (
              <div className="flex gap-1.5">
                <Button variant="primary" disabled={answer.isPending || (scope === "some" && chosen.length === 0)} onClick={() => answer.mutate(false)}>
                  Allow
                </Button>
                <Button disabled={answer.isPending} onClick={() => answer.mutate(true)}>
                  Refuse
                </Button>
              </div>
            )}
          </div>
        </Panel>
      )}
      {failure && <Alert>{failure instanceof ApiError ? failure.message : "Could not reach the controller."}</Alert>}
    </div>
  );
}
