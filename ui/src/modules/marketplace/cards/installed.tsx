import { Link } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState, StatusDot } from "@/design/components/ui/states";
import { needsAttention, paths, useInstallations } from "../api";
import { m } from "../messages";

/**
 * The home screen's card: how many items are installed from catalogs, how
 * many have upgrades and how many need someone, with the way to each.
 * It shows only the shell's words, so the home screen loads nothing more,
 * and the home screen shows it as it is, so it has its own frame and title.
 */
export default function InstalledCard() {
  const intl = useIntl();
  return (
    <Card aria-labelledby="marketplace-card" className="h-full">
      <CardHeader>
        <CardTitle id="marketplace-card">
          {intl.formatMessage(m("marketplace.card.title"))}
        </CardTitle>
      </CardHeader>
      <CardContent>
        <Installed />
      </CardContent>
    </Card>
  );
}

function Installed() {
  const intl = useIntl();
  const list = useInstallations();
  if (list.isPending) {
    return <Skeleton className="h-20 w-full" />;
  }
  if (list.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("marketplace.card.failed"))}
        error={list.error}
        onRetry={() => void list.refetch()}
      />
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
