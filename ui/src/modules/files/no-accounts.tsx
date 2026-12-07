import { Link } from "@tanstack/react-router";
import { type LucideIcon, Plus } from "lucide-react";
import { useIntl } from "react-intl";
import { isOn, useModuleStates, usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { EmptyState } from "@/design/components/ui/states";
import { m } from "./m";

// The editor loads this only when there's no account, so what it shows
// first stays within its budget.

/**
 * What a screen shows before there's an account, whose files, SFTP users
 * and terminals it would show: the first step is opening one, with its
 * hosting on the customers' screen while hosting is on, or on the
 * accounts' screen otherwise.
 */
export function NoAccounts({ icon }: { icon?: LucideIcon }) {
  const intl = useIntl();
  const allowed = usePermission();
  const hosting = isOn(useModuleStates(), "hosting");
  return (
    <EmptyState
      icon={icon}
      title={intl.formatMessage(m("files.account.none"))}
      description={intl.formatMessage(m("files.account.noneHelp"))}
      action={
        allowed("core.account.create") ? (
          <Button asChild>
            <Link to={hosting ? "/hosting/open" : "/accounts?new=1"}>
              <Plus aria-hidden="true" />
              {intl.formatMessage(m("files.account.open"))}
            </Link>
          </Button>
        ) : undefined
      }
    />
  );
}
