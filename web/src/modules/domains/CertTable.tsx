import { ShieldCheck } from "lucide-react";
import { DataTable } from "@/ui/DataTable";
import { EmptyState } from "@/ui/EmptyState";
import { cn } from "@/ui/cn";
import { CertLink, CertNames, CertSource, CertStatus } from "./CertBits";
import { expiry, expiryTone, type useCertificates } from "./lib";

export function CertTable({
  certs,
  empty,
}: {
  certs: ReturnType<typeof useCertificates>["data"];
  empty?: string;
}) {
  return (
    <DataTable
      rows={certs ?? []}
      rowKey={(c) => c.id}
      empty={
        <EmptyState icon={ShieldCheck} title="No certificates">
          {empty ??
            "Request a wildcard certificate (*.example.com) or import one from your provider."}
        </EmptyState>
      }
      columns={[
        {
          header: "Names",
          cell: (c) => (
            <span className="flex items-center gap-2">
              <CertLink c={c} />
              <CertNames names={c.names.slice(1)} max={2} />
            </span>
          ),
        },
        { header: "Status", cell: (c) => <CertStatus c={c} /> },
        { header: "Issued by", cell: (c) => <CertSource c={c} /> },
        {
          header: "Expires",
          cell: (c) => (
            <span
              className={cn(
                expiryTone(c) === "bad" && "text-bad",
                expiryTone(c) === "warn" && "text-warn",
              )}
            >
              {expiry(c)}
            </span>
          ),
        },
        {
          header: "Serves",
          cell: (c) =>
            c.usedBy.length ? (
              `${c.usedBy.length} host${c.usedBy.length === 1 ? "" : "s"}`
            ) : (
              <span className="text-faint">none yet</span>
            ),
        },
      ]}
    />
  );
}
