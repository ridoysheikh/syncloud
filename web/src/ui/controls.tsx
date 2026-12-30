import { useRef, type ButtonHTMLAttributes, type InputHTMLAttributes, type ReactNode, type Ref } from "react";
import { Minus, Plus, Search, X } from "lucide-react";
import { cn } from "./cn";

type ButtonVariant = "primary" | "default" | "ghost" | "danger";

export function Button({
  variant = "default",
  className,
  ...props
}: ButtonHTMLAttributes<HTMLButtonElement> & { variant?: ButtonVariant; ref?: Ref<HTMLButtonElement> }) {
  return (
    <button
      {...props}
      className={cn(
        "inline-flex h-7 items-center justify-center gap-1.5 rounded-btn border px-2.5 text-xs font-medium whitespace-nowrap transition-colors disabled:cursor-not-allowed disabled:opacity-50",
        variant === "primary" && "bg-btn-primary hover:bg-btn-primary-hover border-btn-primary-hover/60 text-white",
        variant === "default" && "bg-btn border-line-strong hover:bg-btn-hover hover:border-line-strong text-fg",
        variant === "ghost" && "text-muted hover:text-fg hover:bg-hover border-transparent",
        variant === "danger" && "bg-btn text-bad border-bad/20 hover:bg-bad/10 hover:border-bad/35",
        className,
      )}
    />
  );
}

export function IconButton({
  label,
  className,
  ...props
}: ButtonHTMLAttributes<HTMLButtonElement> & { label: string }) {
  return (
    <button
      {...props}
      aria-label={label}
      title={label}
      className={cn(
        "text-muted hover:text-fg hover:bg-hover rounded-btn inline-flex size-7 items-center justify-center transition-colors",
        className,
      )}
    />
  );
}

/** A chip value, shown as itself or under a label. */
export type Preset = string | number | { value: string | number; label: ReactNode };

const presetOf = (p: Preset) => (typeof p === "object" ? { value: String(p.value), label: p.label } : { value: String(p), label: p });

/** One row of one-click values. */
export function Presets({ options, value, onPick, disabled }: { options: Preset[]; value?: string; onPick: (value: string) => void; disabled?: boolean }) {
  return (
    <span className="flex flex-wrap gap-1">
      {options.map(presetOf).map((o) => (
        <button
          key={o.value}
          type="button"
          disabled={disabled}
          aria-pressed={o.value === value}
          onClick={() => onPick(o.value)}
          className={cn(
            "rounded-btn inline-flex h-5 items-center gap-1 border px-1.5 text-[11px] transition-colors disabled:cursor-not-allowed disabled:opacity-50",
            o.value === value ? "border-line-accent bg-btn-primary/25 text-fg" : "border-line-strong text-muted hover:text-fg hover:bg-hover",
          )}
        >
          {o.label}
        </button>
      ))}
    </span>
  );
}

/** Sets a value so that React's onChange sees it. */
function setInput(el: HTMLInputElement, value: string) {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

const box = "bg-bg border-control focus-within:border-line-accent rounded-input inline-flex min-w-0 items-center overflow-hidden border text-sm";
const bare = "placeholder:text-faint h-full w-full min-w-0 flex-1 bg-transparent px-2 outline-none";
const stepButton = "text-muted hover:text-fg hover:bg-hover border-line flex h-full w-6 shrink-0 items-center justify-center disabled:pointer-events-none disabled:opacity-40";

/** A text field; numbers get steppers and search boxes a clear button. */
export function Input({
  className,
  unit,
  presets,
  ...props
}: InputHTMLAttributes<HTMLInputElement> & { unit?: string; presets?: Preset[] }) {
  const ref = useRef<HTMLInputElement>(null);
  // A width or height from the caller replaces the default (utilities of the
  // same kind would otherwise fight over CSS order).
  const size = cn(!/(^|\s)(w-|flex-1)/.test(className ?? "") && "w-full", !/(^|\s)h-/.test(className ?? "") && "h-8", className);
  const locked = props.disabled || props.readOnly;
  const set = (v: string) => ref.current && setInput(ref.current, v);
  const nudge = (up: boolean) => {
    const el = ref.current;
    if (!el) return;
    const step = Number(el.step) || 1;
    const next = Math.min(Number(el.max || Infinity), Math.max(Number(el.min || -Infinity), Number(el.value || 0) + (up ? step : -step)));
    setInput(el, String(Math.round(next * 1000) / 1000));
  };
  // The input comes first in the DOM, so a click on a <label> focuses it.
  let field: ReactNode;
  if (props.type === "number") {
    field = (
      <span className={cn(box, "min-w-28", size, props.disabled && "opacity-50")}>
        <input {...props} ref={ref} className={cn(bare, "[appearance:textfield] [&::-webkit-inner-spin-button]:appearance-none")} />
        {unit && <span className="text-faint shrink-0 pr-1.5 text-xs">{unit}</span>}
        <button type="button" tabIndex={-1} aria-hidden disabled={locked} onClick={() => nudge(false)} className={cn(stepButton, "order-first border-r")}>
          <Minus className="size-3" />
        </button>
        <button type="button" tabIndex={-1} aria-hidden disabled={locked} onClick={() => nudge(true)} className={cn(stepButton, "border-l")}>
          <Plus className="size-3" />
        </button>
      </span>
    );
  } else if (props.type === "search") {
    field = (
      <span className={cn(box, size)}>
        <input {...props} ref={ref} className={cn(bare, "pl-1.5 [&::-webkit-search-cancel-button]:appearance-none")} />
        <Search aria-hidden className="text-muted order-first ml-2 size-3.5 shrink-0" />
        {!!props.value && !locked && (
          <button type="button" tabIndex={-1} aria-hidden onClick={() => set("")} className="text-muted hover:text-fg flex h-full w-6 shrink-0 items-center justify-center">
            <X className="size-3.5" />
          </button>
        )}
      </span>
    );
  } else {
    field = (
      <input {...props} ref={ref} className={cn("bg-bg border-control placeholder:text-faint focus:border-line-accent rounded-input border px-2 text-sm outline-none", size)} />
    );
  }
  if (!presets) return field;
  return (
    <span className="flex min-w-0 flex-col gap-1">
      {field}
      <Presets options={presets} value={String(props.value ?? "")} onPick={set} disabled={locked} />
    </span>
  );
}

export function Field({ label, hint, children }: { label: string; hint?: ReactNode; children: ReactNode }) {
  return (
    <label className="flex flex-col gap-1">
      <span className="text-muted text-xs">{label}</span>
      {children}
      {hint && <span className="text-faint text-xs">{hint}</span>}
    </label>
  );
}

const dot: Record<string, string> = {
  ok: "bg-ok",
  warn: "bg-warn",
  bad: "bg-bad",
  info: "bg-info",
  neutral: "bg-neutral",
};

export function StatusBadge({ tone, children }: { tone: keyof typeof dot; children: ReactNode }) {
  return (
    <span className="border-line bg-raised inline-flex h-5 items-center gap-1.5 rounded-sm border px-1.5 text-xs">
      <span className={cn("size-1.5 rounded-full", dot[tone])} />
      {children}
    </span>
  );
}

export function Alert({ tone = "bad", children }: { tone?: "bad" | "warn" | "info"; children: ReactNode }) {
  return (
    <div
      role="alert"
      className={cn(
        "rounded-sm border px-2 py-1.5 text-xs",
        tone === "bad" && "border-bad/20 bg-bad/10 text-bad",
        tone === "warn" && "border-warn/20 bg-warn/10 text-warn",
        tone === "info" && "border-info/20 bg-info/10 text-info",
      )}
    >
      {children}
    </div>
  );
}

/** An on/off switch with a label and an optional hint. */
export function Toggle({
  checked,
  onChange,
  label,
  hint,
  disabled,
}: {
  checked: boolean;
  onChange: (v: boolean) => void;
  label: ReactNode;
  hint?: ReactNode;
  disabled?: boolean;
}) {
  return (
    <label className={cn("flex items-start gap-2", disabled ? "opacity-50" : "cursor-pointer")}>
      <button
        type="button"
        role="switch"
        aria-checked={checked}
        disabled={disabled}
        onClick={() => onChange(!checked)}
        className={cn(
          "mt-0.5 inline-flex h-4 w-7 shrink-0 items-center rounded-full border p-px transition-colors",
          checked ? "bg-btn-primary border-line-accent" : "bg-btn border-control",
        )}
      >
        <span className={cn("size-3 rounded-full transition-transform", checked ? "translate-x-3 bg-white" : "bg-muted translate-x-0")} />
      </button>
      <span className="flex flex-col gap-0.5">
        <span className="text-fg text-xs">{label}</span>
        {hint && <span className="text-faint text-xs">{hint}</span>}
      </span>
    </label>
  );
}
