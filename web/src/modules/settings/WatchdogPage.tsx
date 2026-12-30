import { useState, type FormEvent } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { HeartPulse, Send } from "lucide-react";
import { api, ApiError } from "@/lib/api";
import { PageHeader } from "@/ui/PageHeader";
import { Panel } from "@/ui/Panel";
import { Alert, Button, Field, Input, StatusBadge } from "@/ui/controls";
import { confirmAction } from "@/ui/dialogs";
import { cn, stack } from "@/ui/cn";
import { WatchdogProgram } from "./WatchdogProgram";

interface Heartbeat {
  configured: boolean;
  host?: string;
  lastSuccess?: string;
  lastError?: string;
}

const key = ["settings", "heartbeat"];
const errText = (e: unknown, def: string) =>
  e instanceof ApiError ? e.message : def;

/** Who is told when the whole platform dies (Phase 30h). */
export function WatchdogPage() {
  return (
    <div className={cn("flex flex-col", stack)}>
      <div className="flex flex-col gap-1">
        <PageHeader crumbs={["Settings"]} title="Watchdog" />
        <p className="text-muted text-xs">
          A dead cluster cannot tell you it is dead. Something outside it has to
          notice the silence.
        </p>
      </div>
      <HeartbeatPanel />
      <WatchdogProgram />
    </div>
  );
}

function HeartbeatPanel() {
  const qc = useQueryClient();
  const q = useQuery({
    queryKey: key,
    queryFn: () => api<Heartbeat>("GET", "/settings/heartbeat"),
    refetchInterval: 15_000,
  });
  const [url, setUrl] = useState("");
  const refresh = () => qc.invalidateQueries({ queryKey: key });
  const save = useMutation({
    mutationFn: () => api<Heartbeat>("PUT", "/settings/heartbeat", { url }),
    onSuccess: (v) => {
      qc.setQueryData(key, v);
      setUrl("");
    },
  });
  const test = useMutation({
    mutationFn: () =>
      api<{ sent: boolean; error?: string }>(
        "POST",
        "/settings/heartbeat/test",
      ),
    onSuccess: refresh,
  });
  const remove = useMutation({
    mutationFn: () => api("DELETE", "/settings/heartbeat"),
    onSuccess: () => {
      test.reset();
      refresh();
    },
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    test.reset();
    save.mutate();
  };
  const v = q.data;
  return (
    <Panel
      title="Heartbeat"
      description="The controller calls this address every minute while it is healthy. A free ping service tells you when the calls stop."
      actions={
        v &&
        (!v.configured ? (
          <StatusBadge tone="warn">not set up</StatusBadge>
        ) : v.lastError ? (
          <StatusBadge tone="bad">failing</StatusBadge>
        ) : (
          <StatusBadge tone="ok">calling {v.host}</StatusBadge>
        ))
      }
    >
      <form
        onSubmit={submit}
        className="flex max-w-2xl flex-col gap-3 text-xs"
      >
        <Field
          label={v?.configured ? "Replace the address" : "Address to call"}
          hint="It is a secret: knowing it is enough to fake a call, so it is never shown again."
        >
          <Input
            type="url"
            value={url}
            onChange={(e) => setUrl(e.target.value)}
            placeholder="https://ping.example.com/…"
            className="font-mono"
            autoComplete="off"
            required
          />
        </Field>
        <p className="text-muted">
          At the ping service, expect a call every 1 minute and wait 5 minutes
          before alerting, so that an upgrade does not raise an alarm.
        </p>
        {v?.configured && (
          <p className="text-muted">
            Last answered:{" "}
            {v.lastSuccess
              ? new Date(v.lastSuccess).toLocaleString()
              : "not yet"}
          </p>
        )}
        {v?.lastError && <Alert tone="warn">{v.lastError}</Alert>}
        {save.error && <Alert>{errText(save.error, "Could not save")}</Alert>}
        {remove.error && (
          <Alert>{errText(remove.error, "Could not turn it off")}</Alert>
        )}
        {test.data?.sent && <Alert tone="info">The address answered.</Alert>}
        {test.data && !test.data.sent && (
          <Alert>The call failed: {test.data.error}</Alert>
        )}
        {test.error && <Alert>{errText(test.error, "Could not send")}</Alert>}
        <div className="flex flex-wrap gap-1.5">
          <Button type="submit" variant="primary" disabled={save.isPending}>
            <HeartPulse className="size-3.5" /> Save
          </Button>
          {v?.configured && (
            <>
              <Button
                type="button"
                disabled={test.isPending}
                onClick={() => test.mutate()}
              >
                <Send className="size-3.5" />{" "}
                {test.isPending ? "Sending…" : "Send test"}
              </Button>
              <Button
                type="button"
                variant="ghost"
                disabled={remove.isPending}
                onClick={async () =>
                  (await confirmAction(
                    "Turn the heartbeat off? Nobody outside will notice if the platform dies.",
                  )) && remove.mutate()
                }
              >
                Turn off
              </Button>
            </>
          )}
        </div>
      </form>
    </Panel>
  );
}
