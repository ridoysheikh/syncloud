import { Panel } from "@/ui/Panel";
import type { BackupSettings } from "@/lib/backups";

/** What a person keeps off the servers to rebuild the whole cluster. */
export function CarryPanel({ carry }: { carry: NonNullable<BackupSettings["carry"]> }) {
  const rows: [string, string][] = [
    ["S3 address", carry.url],
    ...(carry.region ? [["Region", carry.region] as [string, string]] : []),
    ["Bucket", carry.bucket],
    ...(carry.prefix ? [["Folder", carry.prefix] as [string, string]] : []),
    ["Access key ID", carry.accessKeyId],
  ];
  return (
    <Panel title="Keep these off the servers">
      <p className="text-muted mb-2 max-w-3xl text-xs">
        With these, the secret access key and the recovery key, the whole cluster can be rebuilt on a new server. Write them
        down again when you change the storage or its keys.
      </p>
      <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-xs">
        {rows.map(([k, v]) => (
          <div key={k} className="contents">
            <dt className="text-muted">{k}</dt>
            <dd className="font-mono break-all">{v}</dd>
          </div>
        ))}
      </dl>
    </Panel>
  );
}
