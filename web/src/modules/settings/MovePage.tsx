import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "@/lib/api";
import { since } from "@/lib/nodes";
import { moveOpen, moveQuery, type Move, type MoveView } from "@/lib/move";
import { PageHeader } from "@/ui/PageHeader";
import { Panel } from "@/ui/Panel";
import { CopyBox } from "@/ui/CopyBox";
import { confirmDialog } from "@/ui/dialogs";
import { Alert, Button, StatusBadge } from "@/ui/controls";
import { cn, stack } from "@/ui/cn";

const labels: Record<Move["state"], string> = {
  waiting: "waiting for the new server",
  copying: "copying ahead",
  preparing: "stopping writes",
  ready: "copying and verifying",
  committed: "handed over",
  failed: "failed",
  cancelled: "cancelled",
};

const tones = { waiting: "info", copying: "info", preparing: "info", ready: "info", committed: "ok", failed: "bad", cancelled: "neutral" } as const;

interface Started {
  move: Move;
  token: string;
  command: string;
}

/** Hands the cluster over to a new server (Phase 29d). */
export function MovePage() {
  const queries = useQueryClient();
  const { data, error } = useQuery(moveQuery);
  const refresh = () => queries.invalidateQueries({ queryKey: moveQuery.queryKey });
  const start = useMutation({ mutationFn: () => api<Started>("POST", "/cluster-move"), onSuccess: refresh });
  const cancel = useMutation({
    mutationFn: () => api<MoveView>("DELETE", "/cluster-move"),
    onSuccess: (view) => {
      start.reset(); // the token is of no use any more
      queries.setQueryData(moveQuery.queryKey, view);
    },
  });
  const move = data?.move;
  const open = moveOpen(move);
  const problems = data?.checks.problems ?? [];
  const warnings = data?.checks.warnings ?? [];
  const started = start.data && open && start.data.move.id === move?.id ? start.data : undefined;
  const askCancel = async () => {
    const ok = await confirmDialog({
      title: "Cancel the move?",
      message: "The cluster carries on here. Anything stopped for the move starts again, and the new server takes nothing over.",
      confirmLabel: "Cancel the move",
      cancelLabel: "Keep moving",
      tone: "danger",
    });
    if (ok) cancel.mutate();
  };
  return (
    <div className={cn("flex flex-col", stack)}>
      <PageHeader title="Move to a new server" status={move && <StatusBadge tone={tones[move.state]}>{labels[move.state]}</StatusBadge>} />
      {error && <Alert>{error.message}</Alert>}
      {start.error && <Alert>{start.error.message}</Alert>}
      {cancel.error && <Alert>{cancel.error.message}</Alert>}
      {move?.state === "failed" && <Alert>The move failed, and the cluster carries on here: {move.problem}</Alert>}
      {move?.state === "committed" && (
        <Alert tone="warn">
          This controller handed the cluster over{move.address ? ` to ${move.address}` : ""} and writes nothing more. Once the new server works, remove SynCloud
          from this one.
        </Alert>
      )}
      {data && !open && move?.state !== "committed" && (
        <Panel title="Move the controller">
          <p className="text-muted mb-2 max-w-3xl text-xs">
            One command on the new server moves the cluster there without losing data. It first copies the databases while everything keeps running. Then
            services that use a database on this server stop for the switch; the rest keep running. Changes are paused until the new server has verified its
            copy, and you can cancel until then. Other servers stay where they are.
          </p>
          {!!problems.length && (
            <Alert>
              Fix these first:
              <ul className="mt-1 flex flex-col gap-0.5">
                {problems.map((p) => (
                  <li key={p}>{p}</li>
                ))}
              </ul>
            </Alert>
          )}
          {warnings.map((w) => (
            <div key={w} className="mt-2">
              <Alert tone="warn">{w}</Alert>
            </div>
          ))}
          <div className="mt-2">
            <Button variant="primary" onClick={() => start.mutate()} disabled={!!problems.length || start.isPending}>
              Start a move
            </Button>
          </div>
        </Panel>
      )}
      {started && move?.state === "waiting" && (
        <Panel title="Run this on the new server">
          <div className="flex flex-col gap-2">
            <CopyBox value={started.command} wrap />
            <p className="text-muted text-xs">It asks for this token and for the recovery key. The token is shown only now and is valid for 1 hour.</p>
            <CopyBox value={started.token} />
          </div>
        </Panel>
      )}
      {move && open && (
        <Panel title="Progress">
          <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 text-xs">
            <dt className="text-muted">Started</dt>
            <dd>{move.createdAt ? since(move.createdAt) : "—"}</dd>
            <dt className="text-muted">This server</dt>
            <dd>{move.step || "waiting for the command to run on the new server"}</dd>
            {move.address && (
              <>
                <dt className="text-muted">New server</dt>
                <dd>
                  {move.address}
                  {move.newStep ? `: ${move.newStep}` : ""}
                </dd>
              </>
            )}
          </dl>
          {move.state === "copying" && <p className="text-muted mt-2 text-xs">Nothing has stopped here yet.</p>}
          {move.newProblem && (
            <div className="mt-2">
              <Alert>The new server reports: {move.newProblem}</Alert>
            </div>
          )}
          {move.state === "waiting" && !started && <p className="text-muted mt-2 text-xs">Lost the token? Cancel and start again.</p>}
          <div className="mt-2">
            <Button onClick={askCancel} disabled={cancel.isPending}>
              Cancel the move
            </Button>
          </div>
        </Panel>
      )}
    </div>
  );
}
