import {
  Cloud,
  Droplets,
  ExternalLink,
  Globe,
  Server,
  Webhook,
} from "lucide-react";
import type { ReactNode } from "react";
import { Field, Input } from "@/ui/controls";

/* The DNS providers SynCloud can write records through, and what each one
   needs to be connected. */

export type ProviderType =
  "cloudflare" | "route53" | "digitalocean" | "hetzner" | "webhook";

/** The two halves of a credential; most types use only the first. */
export interface Credential {
  a: string;
  b: string;
}

interface Kind {
  title: string;
  description: string;
  icon: typeof Cloud;
  fields: { label: string; hint?: string; secret?: boolean; placeholder?: string }[];
  join: (c: Credential) => string;
  help: ReactNode;
}

const link = (href: string) => (
  <a
    href={href}
    target="_blank"
    rel="noreferrer"
    className="text-accent ml-1 inline-flex items-center gap-0.5"
  >
    open <ExternalLink className="size-3" />
  </a>
);
const b = (t: string) => <b className="text-fg">{t}</b>;
const code = (t: string) => <code className="text-fg">{t}</code>;

const token = (label: string) => [{ label, secret: true, placeholder: label }];
const first = (c: Credential) => c.a.trim();

export const providerKinds: Record<ProviderType, Kind> = {
  cloudflare: {
    title: "Cloudflare",
    description: "Records, proxy and origin certificates.",
    icon: Cloud,
    fields: token("API token"),
    join: first,
    help: (
      <>
        <li>
          In Cloudflare open {b("My Profile → API Tokens → Create Token")}
          {link("https://dash.cloudflare.com/profile/api-tokens")}
        </li>
        <li>
          Permissions: {code("Zone · Zone · Read")} and{" "}
          {code("Zone · DNS · Edit")}
        </li>
        <li>
          For origin certificates also:{" "}
          {code("Zone · SSL and Certificates · Edit")}
        </li>
        <li>Zone resources: only the zones SynCloud should manage.</li>
      </>
    ),
  },
  route53: {
    title: "Amazon Route 53",
    description: "Public hosted zones, with an access key.",
    icon: Server,
    fields: [
      { label: "Access key ID", placeholder: "AKIA…" },
      { label: "Secret access key", secret: true },
    ],
    join: (c) => `${c.a.trim()}:${c.b.trim()}`,
    help: (
      <>
        <li>In AWS IAM create a user for SynCloud and an access key for it.</li>
        <li>
          Allow {code("route53:ListHostedZones")},{" "}
          {code("route53:GetHostedZone")},{" "}
          {code("route53:ListResourceRecordSets")} and{" "}
          {code("route53:ChangeResourceRecordSets")}.
        </li>
        <li>Limit the last two to the zones SynCloud should manage.</li>
      </>
    ),
  },
  digitalocean: {
    title: "DigitalOcean",
    description: "Domains in a DigitalOcean account.",
    icon: Droplets,
    fields: token("API token"),
    join: first,
    help: (
      <>
        <li>
          In DigitalOcean open {b("API → Generate New Token")}
          {link("https://cloud.digitalocean.com/account/api/tokens")}
        </li>
        <li>
          Scopes: {code("domain")} read, create, update and delete.
        </li>
      </>
    ),
  },
  hetzner: {
    title: "Hetzner",
    description: "Zones in the Hetzner Console.",
    icon: Globe,
    fields: token("API token"),
    join: first,
    help: (
      <>
        <li>
          In the Hetzner Console open the project that holds the zones, then{" "}
          {b("Security → API tokens")}
          {link("https://console.hetzner.com")}
        </li>
        <li>Permission: {b("Read & Write")}.</li>
        <li>Tokens of the old DNS Console do not work.</li>
      </>
    ),
  },
  webhook: {
    title: "Your own endpoint",
    description: "Any other DNS, through a small service you run.",
    icon: Webhook,
    fields: [
      { label: "Endpoint URL", placeholder: "https://dns.example.net/syncloud" },
      { label: "Shared secret", secret: true },
    ],
    join: (c) => `${c.a.trim()} ${c.b.trim()}`,
    help: (
      <>
        <li>
          SynCloud sends one signed POST for each thing it needs: list zones,
          list, create, change and delete records.
        </li>
        <li>
          The protocol is in the guide “Domains, DNS and certificates”. HTTPS,
          or plain HTTP to a private address.
        </li>
      </>
    ),
  },
};

export const complete = (t: ProviderType, c: Credential) =>
  c.a.trim() !== "" &&
  (providerKinds[t].fields.length === 1 || c.b.trim() !== "");

export function CredentialFields({
  type,
  value,
  onChange,
}: {
  type: ProviderType;
  value: Credential;
  onChange: (c: Credential) => void;
}) {
  return (
    <>
      {providerKinds[type].fields.map((f, i) => (
        <Field
          key={f.label}
          label={f.label}
          hint={
            f.secret
              ? "Sealed in the database, never shown again; replace it any time."
              : f.hint
          }
        >
          <Input
            type={f.secret ? "password" : "text"}
            value={i === 0 ? value.a : value.b}
            onChange={(e) =>
              onChange({ ...value, [i === 0 ? "a" : "b"]: e.target.value })
            }
            autoComplete="off"
            spellCheck={false}
            className="font-mono"
            placeholder={f.placeholder}
          />
        </Field>
      ))}
    </>
  );
}
