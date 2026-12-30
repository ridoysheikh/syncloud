import type { ReactNode } from "react";
import { ChoiceField } from "@/ui/choice";
import { PickList } from "@/ui/PickList";
import { useAddressOptions, validateSource, type Kind } from "./addresses";

/** Addresses picked from the address book, or typed. */
export function AddressList({
  label,
  hint,
  value,
  onChange,
  exclude = ["attempt", "blocked"],
  empty = "anyone",
}: {
  label: string;
  hint?: ReactNode;
  value: string[];
  onChange: (v: string[]) => void;
  exclude?: Kind[];
  /** Shown when nothing is chosen. */
  empty?: string;
}) {
  const { options } = useAddressOptions({ exclude });
  // ChoiceField, not Field: a <label> click would press the first chip.
  return (
    <ChoiceField label={label} hint={hint}>
      <PickList
        label={label}
        value={value}
        onChange={onChange}
        options={options}
        validate={validateSource}
        customLabel="IP or CIDR"
        customPlaceholder="203.0.113.0/24"
        searchPlaceholder="Search known addresses…"
        empty={empty}
      />
    </ChoiceField>
  );
}
