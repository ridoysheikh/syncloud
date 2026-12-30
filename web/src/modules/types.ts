import type { LucideIcon } from "lucide-react";
import type { ReactNode } from "react";

/** A feature area: the shell builds nav and routes from the registry. */
export interface DashboardModule {
  id: string;
  label: string;
  icon: LucideIcon;
  /** Position in the side nav (ascending). */
  order: number;
  /** IAM action needed to see this module. Enforced once IAM lands. */
  permission?: string;
  pages: ModulePage[];
}

export interface ModulePage {
  /** Absolute path, e.g. "/compute/nodes". */
  path: string;
  label: string;
  component: () => ReactNode;
  /** Hide from the side nav (detail pages). */
  hidden?: boolean;
}
