import { useMutation } from "@tanstack/react-query";
import { api, ApiError } from "@/lib/api";
import type { Spec } from "@/lib/workloads";
import { Panel } from "@/ui/Panel";
import { Alert, Button } from "@/ui/controls";
import { cn, gap } from "@/ui/cn";
import { withPorts } from "./model";
import { PortList } from "./PortList";
import { useServicePorts } from "./useServicePorts";

const errText = (e: unknown, fallback: string) => (e instanceof ApiError ? e.message : fallback);

/** The platform-set fields are not part of what the user edits. */
function ownSpec(spec: Spec) {
  const { sharedEnv: _, s3: _s3, redeployedAt: _r, ...own } = spec as Spec & { s3?: unknown };
  return own;
}

/** The ports of one service, editable where they are listed. */
export function ServicePorts({
  path,
  spec,
  project,
  env,
  service,
  dnsName,
  title = "Ports",
}: {
  path: string;
  spec: Spec;
  project: string;
  env: string;
  service: string;
  dnsName: string;
  title?: string;
}) {
  const ports = useServicePorts(path, spec);
  const save = useMutation({
    mutationFn: async () => {
      const finish = ports.after();
      // An unchanged spec deploys nothing: saving an address restarts no task.
      await api("PUT", path, withPorts(ownSpec(spec), ports.form));
      await finish();
    },
  });
  return (
    <Panel
      open
      title={title}
      actions={
        <>
          {ports.dirty && (
            <Button variant="ghost" onClick={() => ports.setForm(null)}>
              Discard
            </Button>
          )}
          <Button variant="primary" disabled={!ports.dirty || !!ports.problem || save.isPending} onClick={() => save.mutate()}>
            {save.isPending ? "Saving…" : "Save"}
          </Button>
        </>
      }
    >
      {ports.loading ? (
        ports.error ? (
          <Alert>{errText(ports.error, "Could not load the ports")}</Alert>
        ) : (
          <p className="text-faint text-xs">Loading…</p>
        )
      ) : (
        <div className={cn("flex flex-col", gap)}>
          <PortList
            value={ports.form}
            onChange={ports.setForm}
            project={project}
            env={env}
            service={service}
            saved={{ path, dnsName, routes: ports.routes }}
          />
          {ports.problem && <Alert tone="warn">{ports.problem}</Alert>}
          {save.error && <Alert>{errText(save.error, "Could not save the ports")}</Alert>}
        </div>
      )}
    </Panel>
  );
}
