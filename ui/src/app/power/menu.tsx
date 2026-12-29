import { Link } from "@tanstack/react-router";
import { Power } from "lucide-react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { DeferredMenu, type MenuEntry } from "@/design/components/ui/deferred-menu";
import { messages } from "../messages";
import { usePermission } from "../modules";
import { powerCommands, powerPath } from "./commands";

/** A menu's entries that restart the server and turn it off, for who may do each. */
export function usePowerEntries(): MenuEntry[] {
  const intl = useIntl();
  const allowed = usePermission();
  return powerCommands
    .filter((c) => allowed(c.permission))
    .map((c) => ({
      kind: "item",
      key: c.action,
      link: true,
      content: (
        <Link to={powerPath} search={{ action: c.action }}>
          <c.icon aria-hidden="true" />
          {intl.formatMessage(c.label)}
        </Link>
      ),
    }));
}

/**
 * The top bar's power button, which restarts the server and turns it off.
 * Phones have no room for it: there the person's own menu has its entries.
 */
export function PowerMenu() {
  const intl = useIntl();
  const entries = usePowerEntries();
  if (entries.length === 0) {
    return null;
  }
  const title = intl.formatMessage(messages.powerTitle);
  return (
    <DeferredMenu
      tooltip={title}
      trigger={
        <Button variant="ghost" size="icon" className="hidden sm:inline-flex" aria-label={title}>
          <Power aria-hidden="true" />
        </Button>
      }
      align="end"
      entries={entries}
    />
  );
}
