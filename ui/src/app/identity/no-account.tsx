import { Link } from "@tanstack/react-router";
import { type LucideIcon, Plus } from "lucide-react";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { EmptyState } from "@/design/components/ui/states";
import { useOpenAccountPath } from "./open-account";

/**
 * What a screen that adds something an account owns, such as a site or a
 * mail domain, shows while there's no account to give it: the first step,
 * opening one where useOpenAccountPath says, for people who may, and whom
 * to ask for everyone else. The words are the screen's own.
 */
export function NoAccountYet({
  icon,
  title,
  help,
  ask,
  open,
}: {
  icon?: LucideIcon;
  title: string;
  /** What to do, for people who may open an account. */
  help: string;
  /** Whom to ask, for people who may not. */
  ask: string;
  /** The button that opens one. */
  open: string;
}) {
  const allowed = usePermission()("core.account.create");
  const to = useOpenAccountPath();
  return (
    <EmptyState
      icon={icon}
      title={title}
      headingLevel={2}
      description={allowed ? help : ask}
      action={
        allowed ? (
          <Button asChild>
            <Link to={to}>
              <Plus aria-hidden="true" />
              {open}
            </Link>
          </Button>
        ) : undefined
      }
    />
  );
}
