import { useState } from "react";
import { Plus, Trash2 } from "lucide-react";
import { Panel } from "@/ui/Panel";
import { Alert, Button, Field, IconButton, Input } from "@/ui/controls";
import { ChoiceField, Segmented } from "@/ui/choice";
import { CopyBox } from "@/ui/CopyBox";
import { useHostnames } from "@/modules/suggest";
import { Combobox } from "@/ui/select";

const install =
  "curl -fsSL https://github.com/ridoysheikh/syncloud/releases/latest/download/install-watchdog.sh | sudo bash -s -- --config ";

type Kind = "telegram" | "slack" | "discord" | "webhook" | "email";

/** The fields of each channel type, as the watchdog reads them. */
const fields: Record<
  Kind,
  { key: string; label: string; type?: string; placeholder?: string }[]
> = {
  telegram: [
    { key: "botToken", label: "Bot token", type: "password" },
    { key: "chatId", label: "Chat ID" },
  ],
  slack: [{ key: "url", label: "Incoming webhook URL", type: "url" }],
  discord: [{ key: "url", label: "Webhook URL", type: "url" }],
  webhook: [{ key: "url", label: "URL", type: "url" }],
  email: [
    { key: "smtpHost", label: "SMTP host", placeholder: "smtp.example.com" },
    { key: "smtpPort", label: "Port", type: "number", placeholder: "587" },
    { key: "username", label: "Username" },
    { key: "password", label: "Password", type: "password" },
    { key: "from", label: "From address", type: "email" },
    { key: "to", label: "To address", type: "email" },
  ],
};
const optional = new Set(["smtpPort", "username", "password"]);

const base64 = (s: string) =>
  btoa(String.fromCharCode(...new TextEncoder().encode(s)));

/** The command that installs the watchdog, written here in the browser:
 * what is typed never reaches the controller. */
export function WatchdogProgram() {
  const [targets, setTargets] = useState([
    {
      name: "cluster",
      url: `${window.location.origin}/api/v1/system/health`,
    },
  ]);
  const [kind, setKind] = useState<Kind>("telegram");
  const [values, setValues] = useState<Record<string, string>>({});
  const urls = useHostnames().map((h) => `https://${h}`);
  const set = (i: number, k: "name" | "url", v: string) =>
    setTargets((t) => t.map((x, j) => (j === i ? { ...x, [k]: v } : x)));

  const complete =
    targets.every((t) => t.name.trim() && /^https?:\/\/./.test(t.url)) &&
    new Set(targets.map((t) => t.name.trim())).size === targets.length &&
    fields[kind].every((f) => optional.has(f.key) || values[f.key]?.trim());

  const channel: Record<string, unknown> = { type: kind };
  for (const f of fields[kind]) {
    const v = values[f.key]?.trim();
    if (!v) continue;
    channel[f.key] =
      f.key === "smtpPort" ? Number(v) : f.key === "to" ? [v] : v;
  }
  const config = JSON.stringify({
    targets: targets.map((t) => ({ name: t.name.trim(), url: t.url.trim() })),
    channels: [channel],
  });

  return (
    <Panel
      title="Watchdog program"
      description="A small program for any machine outside the cluster: another server, a home machine or a Raspberry Pi. It asks every 30 seconds, tells you after 3 minutes of silence, and again when it is back."
    >
      <div className="flex max-w-2xl flex-col gap-3 text-xs">
        {targets.map((t, i) => (
          <div
            key={i}
            className="grid grid-cols-[minmax(0,10rem)_minmax(0,1fr)_auto] items-end gap-1.5"
          >
            <Field label="Name">
              <Input
                value={t.name}
                onChange={(e) => set(i, "name", e.target.value)}
              />
            </Field>
            <Field label="Address that should answer">
              <Combobox
                type="url"
                suggestions={urls}
                value={t.url}
                onChange={(v) => set(i, "url", v)}
                className="font-mono"
              />
            </Field>
            <IconButton
              label="Remove this address"
              disabled={targets.length === 1}
              onClick={() => setTargets((x) => x.filter((_, j) => j !== i))}
            >
              <Trash2 className="size-3.5" />
            </IconButton>
          </div>
        ))}
        <div>
          <Button
            type="button"
            variant="ghost"
            onClick={() =>
              setTargets((t) => [
                ...t,
                { name: `address-${t.length + 1}`, url: "" },
              ])
            }
          >
            <Plus className="size-3.5" /> Watch another cluster or address
          </Button>
        </div>
        <ChoiceField label="Tell me by">
          <Segmented
            label="Tell me by"
            value={kind}
            onChange={(k) => {
              setKind(k);
              setValues({});
            }}
            options={[
              { value: "telegram", label: "Telegram" },
              { value: "slack", label: "Slack" },
              { value: "discord", label: "Discord" },
              { value: "email", label: "Email" },
              { value: "webhook", label: "Webhook" },
            ]}
          />
        </ChoiceField>
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          {fields[kind].map((f) => (
            <Field
              key={`${kind}-${f.key}`}
              label={optional.has(f.key) ? `${f.label} (optional)` : f.label}
            >
              <Input
                type={f.type ?? "text"}
                placeholder={f.placeholder}
                value={values[f.key] ?? ""}
                autoComplete={f.type === "password" ? "new-password" : "off"}
                onChange={(e) =>
                  setValues((v) => ({ ...v, [f.key]: e.target.value }))
                }
              />
            </Field>
          ))}
        </div>
        {complete ? (
          <>
            <p className="text-muted">
              Run this on the other machine. It sends a test message first.
            </p>
            <CopyBox value={install + base64(config)} wrap />
            <Alert tone="info">
              The command contains what you typed, only encoded: treat it like
              a password, and clear it from the shell history afterwards.
              Nothing typed here is sent to SynCloud.
            </Alert>
          </>
        ) : (
          <p className="text-muted">
            Fill in the fields to get the install command.
          </p>
        )}
      </div>
    </Panel>
  );
}
