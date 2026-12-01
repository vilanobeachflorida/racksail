import { Link } from "@tanstack/react-router";
import { Globe } from "lucide-react";
import { useIntl } from "react-intl";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { useSites } from "../api";
import { m } from "../messages";
import { SiteState } from "../parts";

/**
 * The sites at a glance, with those that need someone first. The home
 * screen shows a module's card as it is, so the card has its own frame
 * and title.
 */
export default function SitesCard() {
  const intl = useIntl();
  return (
    <Card aria-labelledby="web-card" className="h-full">
      <CardHeader>
        <CardTitle id="web-card">{intl.formatMessage(m("web.card.title"))}</CardTitle>
      </CardHeader>
      <CardContent>
        <Sites />
      </CardContent>
    </Card>
  );
}

function Sites() {
  const intl = useIntl();
  const list = useSites();
  if (list.isPending) {
    return <Skeleton className="h-24 w-full" />;
  }
  if (list.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("web.card.failed"))}
        error={list.error}
        onRetry={() => void list.refetch()}
      />
    );
  }
  const live = list.sites.filter((s) => !s.deletedAt);
  const trouble = live.filter(
    (s) => s.status?.phase === "degraded" || s.status?.phase === "failed" || s.status?.legacy,
  );
  const shown = [...trouble, ...live.filter((s) => !trouble.includes(s))].slice(0, 4);
  if (live.length === 0) {
    return (
      <div className="flex flex-col items-start gap-2 text-sm">
        <p className="text-muted-foreground">{intl.formatMessage(m("web.card.empty"))}</p>
        <Link to="/web/sites/new" className="text-primary hover:underline">
          {intl.formatMessage(m("web.sites.add"))}
        </Link>
      </div>
    );
  }
  return (
    <div className="flex flex-col gap-3">
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(m("web.card.summary"), { sites: live.length, trouble: trouble.length })}
      </p>
      <ul className="flex flex-col gap-1">
        {shown.map((s) => (
          <li key={s.id}>
            <Link
              to={`/web/sites/${s.id}`}
              className="flex items-center justify-between gap-2 rounded-md px-2 py-1 hover:bg-accent"
            >
              <span className="flex min-w-0 items-center gap-2">
                <Globe className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
                <span className="truncate text-sm">{s.spec.name}</span>
              </span>
              <SiteState site={s} hideLabel />
            </Link>
          </li>
        ))}
      </ul>
      <Link to="/web" className="text-primary text-sm hover:underline">
        {intl.formatMessage(m("web.card.all"))}
      </Link>
    </div>
  );
}
