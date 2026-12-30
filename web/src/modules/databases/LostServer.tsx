import { Field, Input } from "@/ui/controls";
import { ChoiceField, Segmented } from "@/ui/choice";
import { FormSection } from "@/ui/Panel";

/** What happens when every server holding the database is lost. */
export function LostServerSection({
  value,
  onChange,
  engine,
}: {
  /** Minutes before it is restored elsewhere; 0: wait for the server. */
  value: number;
  onChange: (minutes: number) => void;
  engine: "postgres" | "valkey";
}) {
  const restore = value > 0;
  return (
    <FormSection
      title="Lost server"
      description="Used only when no copy is left, so above all by a database without replicas. A replica loses less and is back sooner."
    >
      <ChoiceField
        label="When its server is gone"
        hint={
          !restore
            ? "The database is down until the server returns. Nothing is lost if it does."
            : engine === "postgres"
              ? "Restored from the archive on another server. Writes of about the last minute are lost. The old server's data is kept, and its copy stays stopped if it returns."
              : "Loaded from the last snapshot on another server: writes of about the last 5 minutes are lost, and a cache starts empty. The old server's data is kept, and its copy stays stopped if it returns."
        }
      >
        <Segmented
          label="When its server is gone"
          value={restore ? "restore" : "wait"}
          onChange={(v) => onChange(v === "restore" ? 15 : 0)}
          options={[
            { value: "wait", label: "Wait for it" },
            { value: "restore", label: "Restore elsewhere" },
          ]}
        />
      </ChoiceField>
      {restore && (
        <Field label="After (minutes)" hint="At least 10.">
          <Input
            type="number"
            min={10}
            max={10080}
            value={value}
            onChange={(e) => onChange(Number(e.target.value))}
            className="max-w-40"
          />
        </Field>
      )}
    </FormSection>
  );
}
