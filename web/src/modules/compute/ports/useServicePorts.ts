import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "@/lib/api";
import type { Spec } from "@/lib/workloads";
import { portsForm, portsProblem, routingChanges, type PortRoute, type PortsForm } from "./model";

/** An existing service's port list: what is saved, what is edited, and
    saving the load balancer's part after the spec. */
export function useServicePorts(path: string, spec: Spec) {
  const qc = useQueryClient();
  const routes = useQuery({
    queryKey: ["routing", path],
    queryFn: async () => (await api<{ items: PortRoute[] }>("GET", `${path}/routing`)).items,
    // Server addresses appear as tasks start.
    refetchInterval: 15_000,
  });
  const domains = useQuery({
    queryKey: ["domains", path],
    queryFn: async () => (await api<{ items: { port: string; redirectTo: string }[] }>("GET", `${path}/domains`)).items,
  });
  const [edited, setEdited] = useState<PortsForm | null>(null);
  const withDomains = (domains.data ?? []).filter((d) => !d.redirectTo).map((d) => d.port);
  const current = portsForm(spec, routes.data ?? [], withDomains);
  const form = edited ?? current;
  /** The routing and domain changes as they are now: call it before saving
      the spec, which changes what "current" means. */
  const after = () => {
    const changes = routingChanges(form, edited ? current : undefined);
    const added = form.rows.filter((r) => r.protocol === "http").flatMap((r) => r.domains.map((host) => ({ host, port: r.name })));
    return async () => {
      if (edited && Object.keys(changes).length > 0) await api("PUT", `${path}/routing`, { ports: changes });
      for (const d of added) await api("POST", `${path}/domains`, d);
      setEdited(null);
      await Promise.all(["routing", "domains"].map((k) => qc.invalidateQueries({ queryKey: [k, path] })));
      await qc.invalidateQueries({ queryKey: ["services"] });
    };
  };
  return {
    loading: !routes.data || !domains.data,
    error: routes.error ?? domains.error,
    routes: routes.data ?? [],
    form,
    setForm: setEdited,
    dirty: edited !== null,
    problem: edited ? portsProblem(form) : "",
    after,
  };
}
