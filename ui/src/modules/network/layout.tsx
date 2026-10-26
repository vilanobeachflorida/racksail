import { Link } from "@tanstack/react-router";
import type { ReactNode } from "react";
import { type MessageDescriptor, useIntl } from "react-intl";
import { useShowOnScreen } from "@/app/contributions";
import { usePermission } from "@/app/modules";
import { ErrorState } from "@/design/components/ui/states";
import { useNetworkUpdates } from "./hooks";
import { PendingChange } from "./pending";
import { m } from "./text";

/** The network screens, in the order the section's tabs show them. */
const sections: { to: string; label: MessageDescriptor; permission: string }[] = [
  { to: "/network", label: m("network.nav.interfaces"), permission: "network.interface.read" },
  {
    to: "/network/addresses",
    label: m("network.nav.addresses"),
    permission: "network.address.read",
  },
  { to: "/network/routing", label: m("network.nav.routing"), permission: "network.route.read" },
  {
    to: "/network/firewall",
    label: m("network.nav.firewall"),
    permission: "network.firewall.read",
  },
  { to: "/network/bans", label: m("network.nav.bans"), permission: "network.firewall.read" },
];

function SectionNav() {
  const intl = useIntl();
  const allowed = usePermission();
  return (
    <nav aria-label={intl.formatMessage(m("network.nav.label"))}>
      <ul className="flex flex-wrap gap-1 border-border border-b">
        {sections
          .filter((s) => allowed(s.permission))
          .map((s) => (
            <li key={s.to}>
              <Link
                to={s.to}
                activeOptions={{ exact: true }}
                className="-mb-px flex h-control-md items-center rounded-t-md border-transparent border-b-2 px-3 text-muted-foreground text-sm hover:text-foreground focus-visible:focus-ring-inset data-[status=active]:border-primary data-[status=active]:font-medium data-[status=active]:text-foreground"
              >
                {intl.formatMessage(s.label)}
              </Link>
            </li>
          ))}
      </ul>
    </nav>
  );
}

/**
 * A network screen: its title, the section's tabs, the change waiting to
 * be kept, whose countdown the shell shows in front of every screen, and
 * the screen's own content. It keeps the module's data current and tells
 * the command bar and the assistant which kind it shows.
 */
export function NetworkScreen({
  title,
  description,
  kind,
  actions,
  children,
}: {
  title: MessageDescriptor;
  description: MessageDescriptor;
  /** The kind the screen is about, for the assistant's hints. */
  kind?: string;
  /** Buttons for what the screen offers to do. */
  actions?: ReactNode;
  children: ReactNode;
}) {
  const intl = useIntl();
  useNetworkUpdates();
  useShowOnScreen(kind ? { kind } : null);
  const heading = intl.formatMessage(title);
  return (
    <div className="mx-auto flex w-full max-w-6xl flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex min-w-0 flex-col gap-1">
          <h1 className="font-semibold text-2xl">{heading}</h1>
          <p className="text-muted-foreground">{intl.formatMessage(description)}</p>
        </div>
        {actions ? <div className="flex flex-wrap gap-2">{actions}</div> : null}
      </header>
      <SectionNav />
      <PendingChange />
      {children}
    </div>
  );
}

/** What a part of a network screen shows when what it needs couldn't load. */
export function LoadFailed({ error, onRetry }: { error: unknown; onRetry?: () => void }) {
  const intl = useIntl();
  return (
    <ErrorState
      title={intl.formatMessage(m("network.load_failed"))}
      error={error}
      {...(onRetry ? { onRetry } : {})}
    />
  );
}
