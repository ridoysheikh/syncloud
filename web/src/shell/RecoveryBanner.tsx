import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { moveQuery } from "@/lib/move";
import { recoveryQuery } from "@/lib/recovery";
import { Alert } from "@/ui/controls";

/** Says on every page that the cluster is being recovered or moved, or that
 * this controller writes nothing outside (Phase 29c, 29d). */
export function RecoveryBanner() {
  const { data } = useQuery(recoveryQuery);
  const { data: moving } = useQuery(moveQuery);
  const r = data?.recovery;
  const running = r && !r.finishedAt;
  // This server is being left.
  const state = moving?.move?.state;
  const leaving = state === "preparing" || state === "ready" || state === "committed";
  // This server is the one moved to, still verifying.
  const arriving = r?.drill && r.move;
  if (!leaving && !data?.standby && !running && !r?.drill) return null;
  const text = leaving
    ? state === "committed"
      ? "This controller handed the cluster over to a new server."
      : "The cluster is moving to a new server: changes are paused."
    : arriving
      ? r.move?.cancelled
        ? "The move was cancelled on the old server: nothing was taken over."
        : "Moving the cluster here: the data is copied and verified before this server takes over."
      : r?.drill
        ? "Recovery drill: nothing outside this server is changed, and no service or job starts."
        : data?.standby
          ? `On standby, nothing is written to storage, DNS or other services: ${data.standby}`
          : "This cluster is being recovered. Services start as their data comes back.";
  return (
    <div className="shrink-0 px-1.5 pt-1.5 lg:px-4">
      <Alert tone={!leaving && data?.standby && !r?.drill ? "bad" : "warn"}>
        {text}{" "}
        <Link to={(leaving ? "/settings/move" : "/settings/recovery") as string} className="underline">
          Details
        </Link>
      </Alert>
    </div>
  );
}
