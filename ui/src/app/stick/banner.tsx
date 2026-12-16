import { Link, useRouterState } from "@tanstack/react-router";
import { TriangleAlert } from "lucide-react";
import { useIntl } from "react-intl";
import { useSession } from "../identity/session";
import { ScreenMessages } from "../screens/catalog";
import { m } from "./messages";

const settings = "/settings/usb-stick";

function Banner() {
  const intl = useIntl();
  const there = useRouterState({ select: (s) => s.location.pathname === settings });
  return (
    <section
      aria-label={intl.formatMessage(m("stick.bannerLabel"))}
      className="flex shrink-0 flex-wrap items-center justify-center gap-x-4 gap-y-1 border-warning/40 border-b bg-warning-subtle px-4 py-2 text-foreground text-sm"
    >
      <p className="flex items-center gap-2">
        <TriangleAlert className="size-4 shrink-0 text-warning" aria-hidden="true" />
        {intl.formatMessage(m("stick.banner"))}
      </p>
      {there ? null : (
        <Link
          to={settings}
          className="rounded-sm font-medium text-primary underline underline-offset-4 focus-visible:focus-ring"
        >
          {intl.formatMessage(m("stick.bannerAction"))}
        </Link>
      )}
    </section>
  );
}

/**
 * Says on every screen that a server that runs from a USB stick keeps
 * nothing yet, until its data has a place: whatever people set up before is
 * gone with the next restart.
 */
export default function MemoryBanner() {
  const { session } = useSession();
  if (session?.usbStick !== "memory") {
    return null;
  }
  return (
    <ScreenMessages catalog="stick" fallback={null} optional>
      <Banner />
    </ScreenMessages>
  );
}
