import { Link } from "@tanstack/react-router";
import { useId } from "react";
import { useIntl } from "react-intl";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState, StatusDot } from "@/design/components/ui/states";
import { useOverview } from "../api";
import { m } from "../ids";

/** The hosting business on the home screen: accounts by state, and those that need a look. */
export default function BusinessCard() {
  const intl = useIntl();
  const t = intl.formatMessage;
  const title = useId();
  const overview = useOverview();
  const o = overview.data;
  return (
    <Card aria-labelledby={title} aria-busy={overview.isPending}>
      <CardHeader>
        <CardTitle id={title}>{t(m("hosting.cards.title"))}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {overview.isPending ? (
          <Skeleton className="h-20" />
        ) : overview.isError || !o ? (
          <ErrorState
            title={t(m("hosting.cards.failed"))}
            error={overview.error}
            onRetry={() => void overview.refetch()}
          />
        ) : (
          <>
            <p className="text-sm">
              {t(m("hosting.cards.accounts"), { count: o.accounts, active: o.active })}
            </p>
            <ul className="flex flex-col gap-1.5 text-sm">
              <li>
                <StatusDot
                  status={o.suspended > 0 ? "warning" : "ok"}
                  label={t(m("hosting.cards.suspended"), { count: o.suspended })}
                />
              </li>
              <li>
                <StatusDot
                  status={o.overLimit > 0 ? "error" : o.warning > 0 ? "warning" : "ok"}
                  label={t(m("hosting.cards.limits"), { over: o.overLimit, near: o.warning })}
                />
              </li>
              {(o.removingSoon ?? []).length > 0 ? (
                <li>
                  <StatusDot
                    status="warning"
                    label={t(m("hosting.cards.removing"), { count: (o.removingSoon ?? []).length })}
                  />
                </li>
              ) : null}
            </ul>
            <Link
              to="/hosting/customers"
              className="self-start font-medium text-sm underline-offset-4 hover:underline focus-visible:focus-ring"
            >
              {t(m("hosting.cards.open"))}
            </Link>
          </>
        )}
      </CardContent>
    </Card>
  );
}
