import { queryOptions } from "@tanstack/react-query";
import { api } from "@/lib/api";

export interface NameServer {
  node: string;
  host?: string;
  address: string;
  region?: string;
  zone?: string;
  loadBalancer: boolean;
}

/** The delegated subdomain (GET /global-dns). `zone` is "" while it is off. */
export interface GlobalDNS {
  zone: string;
  challengeZone?: string;
  nameServers: NameServer[];
  candidates: NameServer[];
  suggested: string[];
  records: { name: string; type: string; value: string }[];
  recordErrors: string[];
  warnings: string[];
  projects: { project: string; name: string }[];
  provider: boolean;
  credit: string;
}

export const globalDNSQuery = queryOptions({
  queryKey: ["global-dns"],
  queryFn: () => api<GlobalDNS>("GET", "/global-dns"),
  refetchInterval: 30_000,
});
