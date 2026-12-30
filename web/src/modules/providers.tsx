import { Presets } from "@/ui/controls";

/* Settings of well-known services, filled in with one click. */

export const S3_PROVIDERS = [
  { name: "AWS S3", url: "https://s3.eu-central-1.amazonaws.com", region: "eu-central-1" },
  { name: "Cloudflare R2", url: "https://<account>.r2.cloudflarestorage.com", region: "auto" },
  { name: "Backblaze B2", url: "https://s3.us-west-004.backblazeb2.com", region: "us-west-004" },
  { name: "Wasabi", url: "https://s3.eu-central-1.wasabisys.com", region: "eu-central-1" },
  { name: "DigitalOcean Spaces", url: "https://fra1.digitaloceanspaces.com", region: "fra1" },
  { name: "MinIO", url: "http://minio:9000", region: "us-east-1" },
];

export const SMTP_PROVIDERS = [
  { name: "Gmail", host: "smtp.gmail.com", port: 587 },
  { name: "Microsoft 365", host: "smtp.office365.com", port: 587 },
  { name: "Amazon SES", host: "email-smtp.eu-central-1.amazonaws.com", port: 587 },
  { name: "Resend", host: "smtp.resend.com", port: 587 },
  { name: "Postmark", host: "smtp.postmarkapp.com", port: 587 },
  { name: "Mailgun", host: "smtp.mailgun.org", port: 587 },
  { name: "SendGrid", host: "smtp.sendgrid.net", port: 587 },
];

export const ACME_PROVIDERS = [
  { name: "Let's Encrypt", url: "https://acme-v02.api.letsencrypt.org/directory" },
  { name: "Let's Encrypt staging", url: "https://acme-staging-v02.api.letsencrypt.org/directory" },
  { name: "ZeroSSL", url: "https://acme.zerossl.com/v2/DV90" },
  { name: "Google Trust", url: "https://dv.acme-v02.api.pki.goog/directory" },
  { name: "Buypass", url: "https://api.buypass.com/acme/directory" },
];

/** One chip per provider; picking one fills in its settings. */
export function ProviderChips<T extends { name: string }>({ items, selected, onPick }: { items: T[]; selected: (item: T) => boolean; onPick: (item: T) => void }) {
  return <Presets options={items.map((p) => p.name)} value={items.find(selected)?.name} onPick={(name) => onPick(items.find((p) => p.name === name)!)} />;
}
