import { Link } from "@tanstack/react-router";
import type { ReactNode } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import { ScreenMessages } from "@/app/screens/catalog";
import { Skeleton } from "@/design/components/ui/skeleton";
import { base, useSecurityUpdates } from "./api";
import { SecurityMessages } from "./catalog";
import { m } from "./ids";

/**
 * A screen of the module, with the panel's screens' words and the
 * module's own, kept current as scans run and find and files go into
 * quarantine.
 */
export function SecurityScreen({ children }: { children: ReactNode }) {
  return (
    <ScreenMessages>
      <SecurityMessages>
        <Live />
        <div className="flex flex-col gap-6">
          <Sections />
          {children}
        </div>
      </SecurityMessages>
    </ScreenMessages>
  );
}

function Live() {
  useSecurityUpdates();
  return null;
}

/** The module's screens the person may open, as links between them. */
function Sections() {
  const intl = useIntl();
  const can = usePermission();
  const sections = [
    { to: base, label: m("security.section.overview"), show: can("security.finding.read") },
    {
      to: `${base}/findings`,
      label: m("security.section.findings"),
      show: can("security.finding.read"),
    },
    {
      to: `${base}/quarantine`,
      label: m("security.section.quarantine"),
      show: can("security.quarantine.read"),
    },
    { to: `${base}/scans`, label: m("security.section.scans"), show: can("security.scan.read") },
    {
      to: `${base}/changes`,
      label: m("security.section.integrity"),
      show: can("security.integrity.read"),
    },
  ];
  return (
    <nav aria-label={intl.formatMessage(m("security.sections"))} className="flex flex-wrap gap-2">
      {sections
        .filter((s) => s.show)
        .map((s) => (
          <Link
            key={s.to}
            to={s.to}
            // The overview is current only on its own page; a section's
            // link stays current on the pages below it.
            activeOptions={{ exact: s.to === base }}
            className="rounded-md px-3 py-1.5 text-sm hover:bg-muted focus-visible:focus-ring aria-[current=page]:bg-muted aria-[current=page]:font-medium"
          >
            {intl.formatMessage(s.label)}
          </Link>
        ))}
    </nav>
  );
}

export function Header({
  title,
  description,
  actions,
}: {
  title: string;
  description?: string;
  actions?: ReactNode;
}) {
  usePageTitle(title);
  return (
    <div className="flex flex-wrap items-start justify-between gap-3">
      <div className="flex min-w-0 flex-col gap-1">
        <h1 className="font-semibold text-2xl">{title}</h1>
        {description ? <p className="text-muted-foreground">{description}</p> : null}
      </div>
      {actions ? <div className="flex flex-wrap gap-2">{actions}</div> : null}
    </div>
  );
}

export function Loading() {
  return <Skeleton className="h-40 w-full" />;
}
