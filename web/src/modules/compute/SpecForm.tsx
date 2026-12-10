import { useState } from "react";
import type { Spec } from "@/lib/workloads";
import { Alert, Button, Toggle, Field, Input } from "@/ui/controls";
import { ChoiceField, Segmented } from "@/ui/choice";
import { cn, gap } from "@/ui/cn";
import { ImagePicker } from "@/modules/registry/ImagePicker";
import {
  ResourceFields,
  resourceError,
  resourceForm,
  resourceSpec,
} from "@/modules/projects/Resources";
import {
  VarsEditor,
  toRows,
  toVars,
  varsError,
} from "@/modules/projects/VarsEditor";
import {
  CommandFields,
  commandError,
  commandForm,
  commandSpec,
} from "./CommandOverride";
import { PortsFields, portsForm, portsProblem, portsSpec } from "./PortsFields";

/* The whole task definition as a form: the graphical side of the Spec tab. */

function Section({
  title,
  children,
}: {
  title: string;
  children: React.ReactNode;
}) {
  return (
    <section className="border-line flex flex-col gap-2 rounded-md border p-2">
      <h3 className="text-xs font-semibold">{title}</h3>
      {children}
    </section>
  );
}

export function SpecForm({
  spec,
  pending,
  onDeploy,
}: {
  /** The editable spec (without platform-set fields except sharedEnv). */
  spec: Spec;
  pending: boolean;
  onDeploy: (s: Spec) => void;
}) {
  const [image, setImage] = useState(spec.image);
  const [command, setCommand] = useState(() => commandForm(spec));
  const [net, setNet] = useState(() => portsForm(spec));
  const [res, setRes] = useState(() => resourceForm(spec.resources));
  const [vars, setVars] = useState(() => toRows(spec.env));
  const [strategy, setStrategy] = useState(
    spec.placement.strategy ?? "spread",
  );
  const [rollout, setRollout] = useState({
    circuitBreaker: spec.deployment?.circuitBreaker ?? true,
    rollback: spec.deployment?.rollback ?? true,
    drain: String(spec.deployment?.drainSeconds ?? 5),
  });

  const problem =
    (!image.trim() ? "Choose an image." : "") ||
    commandError(command) ||
    portsProblem(net) ||
    resourceError(res) ||
    varsError(vars) ||
    (!(Number(rollout.drain) >= 0 && Number(rollout.drain) <= 300)
      ? "Drain time is 0–300 seconds."
      : "");

  const deploy = () => {
    const {
      entrypoint: _e,
      command: _c,
      sharedEnv: _s,
      imageDigest,
      ...rest
    } = spec;
    const {
      cpuMode: _cm,
      memoryMode: _mm,
      cpuLimit: _cl,
      memoryLimit: _ml,
      ...resources
    } = spec.resources;
    onDeploy({
      ...rest,
      image: image.trim(),
      // The digest belongs to the old image: a new one is resolved again.
      ...(image.trim() === spec.image && imageDigest ? { imageDigest } : {}),
      ...commandSpec(command),
      ...portsSpec(net),
      resources: { ...resources, ...resourceSpec(res) },
      env: toVars(vars),
      placement: { ...spec.placement, strategy },
      deployment: {
        circuitBreaker: rollout.circuitBreaker,
        rollback: rollout.rollback,
        drainSeconds: Number(rollout.drain),
      },
    });
  };

  return (
    <div className={cn("flex flex-col", gap)}>
      <Section title="Image">
        <ImagePicker value={image} onChange={setImage} />
      </Section>
      <Section title="Command">
        <CommandFields value={command} onChange={setCommand} />
      </Section>
      <Section title="Network and ports">
        <PortsFields value={net} onChange={setNet} />
      </Section>
      <Section title="Resources per task">
        <ResourceFields value={res} onChange={setRes} />
      </Section>
      <Section title="Variables">
        <VarsEditor rows={vars} onChange={setVars} inherited={spec.sharedEnv} />
      </Section>
      <Section title="Placement and rollout">
        <ChoiceField
          label="Placement"
          hint={
            strategy === "spread"
              ? "Tasks go on different nodes when they can."
              : "Tasks fill one node before using the next."
          }
        >
          <div>
            <Segmented
              label="Placement"
              size="sm"
              value={strategy}
              onChange={setStrategy}
              options={[
                { value: "spread", label: "Spread" },
                { value: "binpack", label: "Pack" },
              ]}
            />
          </div>
        </ChoiceField>
        <Toggle
          checked={rollout.circuitBreaker}
          onChange={(v) => setRollout({ ...rollout, circuitBreaker: v })}
          label="Circuit breaker"
          hint="Stop a deployment whose new tasks keep failing."
        />
        <Toggle
          checked={rollout.rollback}
          disabled={!rollout.circuitBreaker}
          onChange={(v) => setRollout({ ...rollout, rollback: v })}
          label="Roll back automatically"
        />
        <Field label="Drain time (seconds)">
          <Input
            value={rollout.drain}
            onChange={(e) => setRollout({ ...rollout, drain: e.target.value })}
            inputMode="numeric"
            className="w-28"
          />
        </Field>
      </Section>
      {problem && <Alert tone="warn">{problem}</Alert>}
      <div>
        <Button
          variant="primary"
          disabled={!!problem || pending}
          onClick={deploy}
        >
          {pending ? "Deploying…" : "Deploy as new revision"}
        </Button>
      </div>
    </div>
  );
}
