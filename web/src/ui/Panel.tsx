import { createContext, useContext, useId, type ReactNode } from "react";
import { cn, pad } from "./cn";

/*
 * Cards, one deep. A Panel is the card of a page; whatever sits inside it is
 * open space told apart by headings, labels, rules and gaps. A Panel or a
 * FormSections inside a card draws no second box, so padding never stacks.
 * Draw no other wrapper inside a card except a field, a code or log box, or
 * a choice the user clicks.
 */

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
}: {
  title?: ReactNode;
  /** A line under the title. */
  description?: ReactNode;
  actions?: ReactNode;
  children: ReactNode;
  className?: string;
}) {
  const nested = useNested();
  const Heading = nested ? "h3" : "h2";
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

/**
 * A group of a long form or a settings page: what it is on the left, its
 * fields on the right (stacked on narrow screens), ruled off from the next
 * group. Put them in <FormSections>.
 */
export function FormSection({
  title,
  description,
  children,
}: {
  title: ReactNode;
  description?: ReactNode;
  children: ReactNode;
}) {
  const id = useId();
  const nested = useNested();
  const Heading = nested ? "h3" : "h2";
  return (
    // The columns follow the room the form has, not the screen: a wizard's
    // step rail or a side column leaves less of it.
    <section aria-labelledby={id} className="@container min-w-0 py-4 first:pt-0 last:pb-0">
      <div className="grid min-w-0 grid-cols-1 gap-x-6 gap-y-2.5 @2xl:grid-cols-[13rem_minmax(0,1fr)]">
        <div className="flex min-w-0 flex-col gap-1">
          <Heading id={id} className="text-fg text-sm font-semibold">
            {title}
          </Heading>
          {description && <p className="text-faint text-xs leading-snug">{description}</p>}
        </div>
        <NestedContext.Provider value>
          <div className="flex min-w-0 flex-col gap-3">{children}</div>
        </NestedContext.Provider>
      </div>
    </section>
  );
}

/** The FormSections of a page: one card, its groups ruled off inside it. */
export function FormSections({ children, className }: { children: ReactNode; className?: string }) {
  const nested = useNested();
  return (
    <div className={cn("min-w-0", !nested && cn(card, pad), className)}>
      <NestedContext.Provider value>
        <div className="divide-line-strong flex min-w-0 flex-col divide-y">{children}</div>
      </NestedContext.Provider>
    </div>
  );
}
