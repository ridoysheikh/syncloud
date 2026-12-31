import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useParams } from "@tanstack/react-router";
import { api, ApiError } from "@/lib/api";
import { PageHeader } from "@/ui/PageHeader";
import { Panel } from "@/ui/Panel";
import { Segmented } from "@/ui/choice";
import { Alert, Button, StatusBadge } from "@/ui/controls";
import { cn, stack } from "@/ui/cn";
import { requestTone, when, type AgentRequest } from "./lib";

function Json({ value }: { value: unknown }) {
  return (
    <pre className="bg-bg border-line-strong rounded-input max-h-96 overflow-auto border p-1.5 font-mono text-xs break-all whitespace-pre-wrap">
      {JSON.stringify(value, null, 2)}
    </pre>
  );
}

/** The person's answer to one change an agent asked for. */
export function ApproveAgentPage() {
  const { id } = useParams({ strict: false }) as { id: string };
  const qc = useQueryClient();
  const key = ["mcp", "request", id];
  const { data: request, error } = useQuery({
    queryKey: key,
    queryFn: () => api<AgentRequest>("GET", `/mcp/requests/${id}`),
    refetchInterval: (q) => (q.state.data?.status === "pending" || q.state.data?.status === "approved" ? 3000 : false),
  });
  const [remember, setRemember] = useState<"0" | "5" | "10">("0");
  const decide = useMutation({
    mutationFn: (approve: boolean) =>
      approve
        ? api<AgentRequest>("POST", `/mcp/requests/${id}/approve`, { rememberMinutes: request?.confirm ? 0 : Number(remember) })
        : api<AgentRequest>("POST", `/mcp/requests/${id}/deny`),
    onSuccess: (answered) => qc.setQueryData(key, answered),
    onError: () => void qc.invalidateQueries({ queryKey: key }),
  });
  const failure = decide.error ?? error;

  return (
    <div className={cn("flex max-w-3xl flex-col", stack)}>
      <PageHeader
        crumbs={["API & CLI", "Connected agents"]}
        title="Change asked by an agent"
        status={request && <StatusBadge tone={requestTone[request.status]}>{request.status}</StatusBadge>}
      />
      {request && (
        <Panel title={request.summary}>
          <div className="flex flex-col gap-3 text-xs">
            <p className="text-muted">
              Asked by {request.client || "a disconnected agent"} from {request.ip} on {when(request.createdAt)}.
            </p>
            <p className="font-mono break-all">
              {request.method} {request.path}
              {request.query && `?${request.query}`}
            </p>
            {request.body !== undefined && (
              <div className="flex flex-col gap-1">
                <span className="text-muted">
                  {request.merge ? "Changes to what is there now: only what is listed changes, and null removes." : "Sent with it:"}
                </span>
                <Json value={request.body} />
              </div>
            )}
            {request.status === "pending" && (
              <>
                {request.confirm ? (
                  <Alert tone="warn">This kind of change is asked about every time.</Alert>
                ) : (
                  <div className="flex flex-col gap-1">
                    <span className="text-muted">Ask again for this agent's next changes?</span>
                    <Segmented
                      label="Ask again"
                      value={remember}
                      onChange={setRemember}
                      options={[
                        { value: "0", label: "Every time" },
                        { value: "5", label: "Not for 5 minutes" },
                        { value: "10", label: "Not for 10 minutes" },
                      ]}
                    />
                  </div>
                )}
                <div className="flex gap-1.5">
                  <Button variant="primary" disabled={decide.isPending} onClick={() => decide.mutate(true)}>
                    {decide.isPending ? "Working…" : "Approve"}
                  </Button>
                  <Button variant="danger" disabled={decide.isPending} onClick={() => decide.mutate(false)}>
                    Deny
                  </Button>
                </div>
                <p className="text-faint">Unanswered, it expires at {when(request.expiresAt)}.</p>
              </>
            )}
            {request.result !== undefined && (
              <div className="flex flex-col gap-1">
                <span className="text-muted">Answer ({request.httpStatus}). Only you see it in full.</span>
                <Json value={request.result} />
              </div>
            )}
          </div>
        </Panel>
      )}
      {failure && <Alert>{failure instanceof ApiError ? failure.message : "Could not reach the controller."}</Alert>}
    </div>
  );
}
