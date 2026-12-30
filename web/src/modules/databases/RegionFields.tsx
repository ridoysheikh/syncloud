import { useRegions } from "@/lib/nodes";
import { Field, Toggle } from "@/ui/controls";
import { Select } from "@/ui/select";
import { ChipSelect, ChoiceField } from "@/ui/choice";
import { FormSection } from "@/ui/Panel";

export interface RegionForm {
  /** "": the project's home region. */
  homeRegion: string;
  regions: string[];
  failoverAcrossRegions: boolean;
}

/** Where a database's members live; nothing while no server has a region. */
export function RegionSection({
  value,
  onChange,
}: {
  value: RegionForm;
  onChange: (patch: Partial<RegionForm>) => void;
}) {
  const known = useRegions([value.homeRegion, ...value.regions]);
  if (known.length === 0) return null;
  return (
    <FormSection title="Regions">
      <Field
        label="Home region"
        hint="The primary and a replica live here, in different zones. Only copies here are synchronous."
      >
        <Select
          value={value.homeRegion}
          onChange={(v) => onChange({ homeRegion: v })}
          className="w-full max-w-80"
        >
          <option value="">the project's home region</option>
          {known.map((r) => (
            <option key={r} value={r}>
              {r}
            </option>
          ))}
        </Select>
      </Field>
      <ChoiceField
        label="Further replicas in"
        hint="Replicas beyond the first go to these regions."
      >
        <ChipSelect
          label="Further regions"
          value={value.regions}
          onChange={(v) => onChange({ regions: v })}
          options={known
            .filter((r) => r !== value.homeRegion)
            .map((r) => ({ value: r, label: r }))}
        />
      </ChoiceField>
      <Toggle
        checked={value.failoverAcrossRegions}
        onChange={(v) => onChange({ failoverAcrossRegions: v })}
        label="Take over from another region"
        hint="When the home region has no copy left, a distant one becomes primary. The last writes it had not received are lost. Off: the database waits for the home region."
      />
    </FormSection>
  );
}
