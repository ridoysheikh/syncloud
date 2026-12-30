import { createContext, useContext, type ReactNode } from "react";
import { cn, gap, pad } from "./cn";

// Cards never nest: a Panel or FormSection inside a card is a titled subsection.
// `<Panel open>` is a page heading with no box.

/** True inside a card: a Panel there is a titled subsection. */
export const NestedContext = createContext(false);

/** Whether the caller renders inside a card. */
export function useNested() {
  return useContext(NestedContext);
}

/** The card's own look. */
const card = "bg-surface border-line rounded-md border";

/** A titled card; inside another card, a titled subsection. */
export function Panel({
  title,
  description,
  actions,
  children,
  className,
  open,
}: {
  title?: ReactNode;
  /** A line under the title. */
  description?: ReactNode;
  actions?: ReactNode;
  children: ReactNode;
  className?: string;
  /** No card: the title and actions on the open page, with Groups under them. */
  open?: boolean;
}) {
  const nested = useNested();
  const Heading = nested ? "h3" : "h2";
  if (open) {
    return (
      <section className={cn("flex min-w-0 flex-col", gap, className)}>
        {(title || actions) && (
          <header className="flex flex-wrap items-center justify-between gap-x-2 gap-y-1">
            <h2 className="text-fg min-w-0 truncate text-sm font-semibold">{title}</h2>
            {actions && <div className="ml-auto flex min-w-0 flex-wrap items-center gap-1">{actions}</div>}
          </header>
        )}
        {description && <p className="text-faint -mt-1 text-xs">{description}</p>}
        <NestedContext.Provider value={false}>{children}</NestedContext.Provider>
      </section>
    );
  }
  return (
    <section className={cn("min-w-0", nested ? "flex flex-col gap-1.5" : card, className)}>
      {(title || actions) && (
        // Actions wrap under the title on narrow screens instead of overflowing.
        <header
          className={cn(
            "flex flex-wrap items-center justify-between gap-x-2 gap-y-1",
            nested ? "min-h-6" : "border-line min-h-8 border-b px-1.5 py-0.5 sm:px-2 md:px-3 lg:px-4",
          )}
        >
          <Heading
            className={cn(
              "min-w-0 truncate text-xs",
              nested ? "text-fg font-semibold" : "text-muted font-medium tracking-wide uppercase",
            )}
          >
            {title}
          </Heading>
          {actions && <div className="ml-auto flex min-w-0 flex-wrap items-center gap-1">{actions}</div>}
        </header>
      )}
      <NestedContext.Provider value>
        <div className={cn("min-w-0", !nested && pad)}>
          {description && <p className="text-faint mb-2 text-xs">{description}</p>}
          {children}
        </div>
      </NestedContext.Provider>
    </section>
  );
}

/** One group of settings: a card, or a ruled subsection inside a card. */
export function Group({
  title,
  description,
  actions,
  children,
  className,
}: {
  title?: ReactNode;
  description?: ReactNode;
  actions?: ReactNode;
  children: ReactNode;
  className?: string;
}) {
  const nested = useNested();
  const Heading = nested ? "h4" : "h3";
  const head = (title || actions) && (
    <header className={cn("flex min-w-0 items-start justify-between gap-2", !nested && "border-line border-b px-1.5 py-1.5 sm:px-2 md:px-3 lg:px-4")}>
      <div className="flex min-w-0 flex-col gap-0.5">
        <Heading className={cn("min-w-0", nested ? "text-muted text-xs font-semibold" : "text-fg text-sm font-semibold")}>
          {title}
        </Heading>
        {description && <p className="text-faint text-xs leading-snug">{description}</p>}
      </div>
      {actions && <div className="flex shrink-0 items-center gap-1">{actions}</div>}
    </header>
  );
  return (
    <section className={cn("@container flex min-w-0 flex-col", nested ? "gap-2" : cn(card, "overflow-hidden"), className)}>
      {head}
      <NestedContext.Provider value>
        <div className={cn("flex min-w-0 flex-col gap-3", !nested && pad)}>{children}</div>
      </NestedContext.Provider>
    </section>
  );
}

/** A group in a long form; put them in <FormSections>. */
export function FormSection({
  title,
  description,
  children,
}: {
  title: ReactNode;
  description?: ReactNode;
  children: ReactNode;
}) {
  const nested = useNested();
  if (!nested) return <Group title={title} description={description}>{children}</Group>;
  return (
    <div className="border-line-strong min-w-0 border-t py-3 first:border-t-0 first:pt-0 last:pb-0">
      <Group title={title} description={description}>{children}</Group>
    </div>
  );
}

/** The FormSections of a page: open space, a card per group. Inside a card
    the groups are ruled off instead. */
export function FormSections({ children, className }: { children: ReactNode; className?: string }) {
  const nested = useNested();
  return <div className={cn("flex min-w-0 flex-col", nested ? "gap-0" : gap, className)}>{children}</div>;
}
