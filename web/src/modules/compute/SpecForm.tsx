import { useState } from "react";
import { ApiError } from "@/lib/api";
import type { Spec } from "@/lib/workloads";
import { Alert, Button, Toggle, Field, Input } from "@/ui/controls";
import { ChipSelect, ChoiceField, Segmented } from "@/ui/choice";
import { useRegions } from "@/lib/nodes";
import { FormSection, FormSections, Panel } from "@/ui/Panel";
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
import { withPorts } from "./ports/model";
import { PortList } from "./ports/PortList";
import { useServicePorts } from "./ports/useServicePorts";

/* The whole task definition as a form: the graphical side of the Spec tab. */

export function SpecForm({
  spec,
  pending,
  onDeploy,
  path,
  project,
  env,
  service,
  dnsName,
}: {
  /** The editable spec (without platform-set fields except sharedEnv). */
  spec: Spec;
  pending: boolean;
  /** Resolves once the new definition is saved. */
  onDeploy: (s: Spec) => Promise<unknown>;
  path: string;
  project: string;
  env: string;
  service: string;
  dnsName: string;
}) {
  const [image, setImage] = useState(spec.image);
  const [command, setCommand] = useState(() => commandForm(spec));
  const ports = useServicePorts(path, spec);
  const [saveError, setSaveError] = useState("");
  const [res, setRes] = useState(() => resourceForm(spec.resources));
  const [vars, setVars] = useState(() => toRows(spec.env));
  const [strategy, setStrategy] = useState(
    spec.placement.strategy ?? "spread",
  );
  const [inRegions, setInRegions] = useState(spec.placement.regions ?? []);
  const regions = useRegions(inRegions);
  const [rollout, setRollout] = useState({
    circuitBreaker: spec.deployment?.circuitBreaker ?? true,
    rollback: spec.deployment?.rollback ?? true,
    drain: String(spec.deployment?.drainSeconds ?? 5),
  });

  const problem =
    (!image.trim() ? "Choose an image." : "") ||
    commandError(command) ||
    ports.problem ||
    resourceError(res) ||
    varsError(vars) ||
    (!(Number(rollout.drain) >= 0 && Number(rollout.drain) <= 300)
      ? "Drain time is 0–300 seconds."
      : "");

  const deploy = async () => {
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
    const finish = ports.after();
    setSaveError("");
    const next = withPorts({
      ...rest,
      image: image.trim(),
      // The digest belongs to the old image: a new one is resolved again.
      ...(image.trim() === spec.image && imageDigest ? { imageDigest } : {}),
      ...commandSpec(command),
      resources: { ...resources, ...resourceSpec(res) },
      env: toVars(vars),
      placement: { ...spec.placement, strategy, regions: inRegions },
      deployment: {
        circuitBreaker: rollout.circuitBreaker,
        rollback: rollout.rollback,
        drainSeconds: Number(rollout.drain),
      },
    }, ports.form);
    try {
      await onDeploy(next);
    } catch {
      return; // the editor shows why
    }
    try {
      await finish(); // the addresses of the ports
    } catch (e) {
      setSaveError(e instanceof ApiError ? e.message : "The addresses could not be saved");
    }
  };

  return (
    <div className="flex min-w-0 flex-col gap-3 md:gap-4">
      <FormSections>
        <FormSection title="Image" description="The container image every task runs.">
          <ImagePicker value={image} onChange={setImage} />
        </FormSection>
        <FormSection title="Command" description="What the containers run when they start.">
          <CommandFields value={command} onChange={setCommand} />
        </FormSection>
        <Panel
          open
          title="Network and ports"
          description="The ports it listens on, how each one is reached, and how its health is checked."
        >
          {ports.loading ? (
            <p className="text-faint text-xs">Loading…</p>
          ) : (
            <PortList
              value={ports.form}
              onChange={ports.setForm}
              project={project}
              env={env}
              service={service}
              saved={{ path, dnsName, routes: ports.routes }}
            />
          )}
        </Panel>
        <FormSection title="Resources per task" description="The CPU and memory of each task.">
          <ResourceFields value={res} onChange={setRes} />
        </FormSection>
        <FormSection title="Variables" description="The environment variables of its tasks.">
          <VarsEditor rows={vars} onChange={setVars} inherited={spec.sharedEnv} />
        </FormSection>
        <FormSection
          title="Placement and rollout"
          description="Which nodes tasks go to, and how a new revision replaces the old one."
        >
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
          {regions.length > 1 && (
            <ChoiceField
              label="Regions"
              hint={
                inRegions.length
                  ? "Each chosen region gets at least one task."
                  : "None chosen: the project's home region."
              }
            >
              <ChipSelect
                label="Regions"
                value={inRegions}
                onChange={setInRegions}
                options={regions.map((r) => ({ value: r, label: r }))}
              />
            </ChoiceField>
          )}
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
              type="number" min={0} unit="s" presets={[0, 10, 30, 60].map((s) => ({ value: s, label: `${s} s` }))} value={rollout.drain}
              onChange={(e) => setRollout({ ...rollout, drain: e.target.value })}
              inputMode="numeric"
              className="w-28"
            />
          </Field>
        </FormSection>
      </FormSections>
      <div className="flex flex-col gap-2">
        {problem && <Alert tone="warn">{problem}</Alert>}
        {saveError && <Alert>{saveError}</Alert>}
        <div>
          <Button
            variant="primary"
            disabled={!!problem || pending}
            onClick={() => void deploy()}
          >
            {pending ? "Deploying…" : "Deploy as new revision"}
          </Button>
        </div>
      </div>
    </div>
  );
}
