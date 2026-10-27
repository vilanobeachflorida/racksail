import { Link } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { Skeleton } from "@/design/components/ui/skeleton";
import { StatusDot } from "@/design/components/ui/states";
import { needsAttention, paths, useInstallations } from "../api";
import { m } from "../messages";

/**
 * The home screen's card: how many items are installed from catalogs, how
 * many have upgrades and how many need someone, with the way to each.
 * It shows only the shell's words, so the home screen loads nothing more.
 */
export default function InstalledCard() {
  const intl = useIntl();
  const list = useInstallations();
  if (list.isPending) {
    return <Skeleton className="h-20 w-full" />;
  }
  if (list.isError) {
    return (
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(m("marketplace.card.failed"))}
      </p>
    );
  }
  const all = list.data ?? [];
  const upgrades = all.filter((i) => i.upgrade).length;
  const trouble = all.filter(needsAttention).length;
  return (
    <div className="flex flex-col gap-3">
      {all.length === 0 ? (
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("marketplace.card.empty"))}
        </p>
      ) : (
        <ul className="flex flex-col gap-1.5 text-sm">
          <li>{intl.formatMessage(m("marketplace.card.summary"), { installed: all.length })}</li>
          <li>
            <StatusDot
              status={upgrades > 0 ? "pending" : "ok"}
              label={intl.formatMessage(m("marketplace.card.upgrades"), { upgrades })}
            />
          </li>
          {trouble > 0 ? (
            <li>
              <StatusDot
                status="warning"
                label={intl.formatMessage(m("marketplace.card.trouble"), { count: trouble })}
              />
            </li>
          ) : null}
        </ul>
      )}
      <div className="flex flex-wrap gap-4 text-sm">
        {all.length > 0 ? (
          <Link to={paths.installed} className="text-primary hover:underline">
            {intl.formatMessage(m("marketplace.card.installed"))}
          </Link>
        ) : null}
        <Link to={paths.browse} className="text-primary hover:underline">
          {intl.formatMessage(m("marketplace.card.browse"))}
        </Link>
      </div>
    </div>
  );
}
