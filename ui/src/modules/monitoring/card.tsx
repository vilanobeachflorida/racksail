import { Link } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState, StatusDot } from "@/design/components/ui/states";
import { useFormat } from "@/lib/format";
import { useMonitoringPulse, useOverview } from "./api";
import { MonitoringMessages } from "./catalog";
import { m } from "./ids";
import { base } from "./parts";

function Loading() {
  return (
    <div className="flex flex-col gap-2" aria-busy="true">
      <Skeleton className="h-4 w-2/3" />
      <Skeleton className="h-4 w-1/2" />
    </div>
  );
}

/**
 * The home screen's card: the server now, and what is down, firing or
 * holding. The home screen shows a module's card as it is, so the card has
 * the frame and title of the screen's own.
 */
export default function MonitoringCard() {
  const intl = useIntl();
  return (
    <Card aria-labelledby="monitoring-card-title">
      <CardHeader>
        <CardTitle id="monitoring-card-title">
          <Link to={base} className="hover:underline focus-visible:focus-ring">
            {intl.formatMessage(m("monitoring.card.title"))}
          </Link>
        </CardTitle>
      </CardHeader>
      <CardContent>
        <MonitoringMessages optional fallback={<Loading />}>
          <Summary />
        </MonitoringMessages>
      </CardContent>
    </Card>
  );
}

function Summary() {
  const intl = useIntl();
  const f = useFormat();
  useMonitoringPulse();
  const overview = useOverview();
  const o = overview.data;
  if (overview.isPending) {
    return <Loading />;
  }
  if (!o) {
    return (
      <ErrorState
        title={intl.formatMessage(m("monitoring.card.failed"))}
        error={overview.error}
        onRetry={() => void overview.refetch()}
      />
    );
  }
  const problems = o.servicesDown + o.checksDown + o.alertsFiring + o.warnings;
  return (
    <div className="flex flex-col gap-3">
      {o.system ? (
        <dl className="grid grid-cols-2 gap-3">
          <div className="flex flex-col gap-0.5">
            <dt className="text-muted-foreground text-xs">
              {intl.formatMessage(m("monitoring.overview.cpu"))}
            </dt>
            <dd className="font-medium text-lg tabular-nums">
              {o.system.cpu === undefined ? f.none : f.percent(o.system.cpu / 100)}
            </dd>
          </div>
          <div className="flex flex-col gap-0.5">
            <dt className="text-muted-foreground text-xs">
              {intl.formatMessage(m("monitoring.overview.memory"))}
            </dt>
            <dd className="font-medium text-lg tabular-nums">
              {o.system.memoryPercent === undefined
                ? f.none
                : f.percent(o.system.memoryPercent / 100)}
            </dd>
          </div>
        </dl>
      ) : null}
      {problems === 0 ? (
        <StatusDot status="ok" label={intl.formatMessage(m("monitoring.card.allWell"))} />
      ) : (
        <ul className="flex flex-col gap-1 text-sm">
          {o.servicesDown > 0 ? (
            <li>
              <Link to={`${base}/services`} className="hover:underline focus-visible:focus-ring">
                <StatusDot
                  status="error"
                  label={intl.formatMessage(m("monitoring.card.servicesDown"), {
                    count: o.servicesDown,
                  })}
                />
              </Link>
            </li>
          ) : null}
          {o.checksDown > 0 ? (
            <li>
              <Link to={`${base}/services`} className="hover:underline focus-visible:focus-ring">
                <StatusDot
                  status="error"
                  label={intl.formatMessage(m("monitoring.card.checksDown"), {
                    count: o.checksDown,
                  })}
                />
              </Link>
            </li>
          ) : null}
          {o.alertsFiring > 0 ? (
            <li>
              <Link to={`${base}/alerts`} className="hover:underline focus-visible:focus-ring">
                <StatusDot
                  status="warning"
                  label={intl.formatMessage(m("monitoring.card.alertsFiring"), {
                    count: o.alertsFiring,
                  })}
                />
              </Link>
            </li>
          ) : null}
          {o.warnings > 0 ? (
            <li>
              <Link to={`${base}/alerts`} className="hover:underline focus-visible:focus-ring">
                <StatusDot
                  status="warning"
                  label={intl.formatMessage(m("monitoring.card.warnings"), { count: o.warnings })}
                />
              </Link>
            </li>
          ) : null}
        </ul>
      )}
    </div>
  );
}
