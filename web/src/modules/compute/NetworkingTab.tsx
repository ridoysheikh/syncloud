import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api } from "@/lib/api";
import { useProjects, type Spec } from "@/lib/workloads";
import { Panel } from "@/ui/Panel";
import { Button } from "@/ui/controls";
import { cn, gap } from "@/ui/cn";
import { ProjectIngressPanel } from "@/modules/projects/ProjectIngress";
import { ProtectionPanel } from "@/modules/projects/ProjectProtection";
import { ServicePorts } from "./ports/ServicePorts";

/* Service › Networking: the service's ports with how each is reached, and the
   load balancer they are reached through, on one page. */

interface Ingress {
  nodes: { name: string; address: string; state: string }[];
  targets: string[];
}

/** The project's load balancer, with its settings in place. */
function LoadBalancer({ project }: { project: string }) {
  const [open, setOpen] = useState(false);
  const ingress = useQuery({
    queryKey: ["ingress", project],
    queryFn: () => api<Ingress>("GET", `/projects/${encodeURIComponent(project)}/ingress`),
    retry: false,
  });
  const environments = useProjects().data?.find((p) => p.name === project)?.environments;
  const d = ingress.data;
  const served = d?.nodes.length
    ? d.nodes.map((n) => `${n.name}${n.address ? ` (${n.address})` : ""}`).join(", ")
    : `the controller${d?.targets.length ? ` (${d.targets.join(", ")})` : ""}`;
  return (
    <Panel
      title="Load balancer"
      actions={<Button onClick={() => setOpen(!open)}>{open ? "Hide settings" : "Settings"}</Button>}
    >
      <div className="flex flex-col gap-2">
        <p className="text-muted text-xs">
          URLs and load balancer ports of this project are served by <span className="text-fg">{served}</span>. Its
          settings apply to every service of {project}.
        </p>
        {open && (
          <>
            <ProjectIngressPanel project={project} />
            {environments && <ProtectionPanel project={project} environments={environments} />}
          </>
        )}
      </div>
    </Panel>
  );
}

export function NetworkingTab(props: { path: string; spec: Spec; project: string; env: string; service: string; dnsName: string }) {
  return (
    <div className={cn("flex flex-col", gap)}>
      <ServicePorts {...props} />
      {props.spec.network !== "host" && <LoadBalancer project={props.project} />}
    </div>
  );
}
