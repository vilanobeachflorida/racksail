import { Link } from "@tanstack/react-router";
import { Lock, Zap } from "lucide-react";
import { useIntl } from "react-intl";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Badge } from "@/design/components/ui/display";
import type { Pool } from "./data";
import { m } from "./ids";
import { base, HealthDot, layoutName, TypeBadge, UsageBar } from "./parts";

/** What a pool can lose, in a sentence. */
export function RedundancyLine({ pool }: { pool: Pool }) {
  const intl = useIntl();
  const count = pool.status?.redundancy ?? 0;
  const parity = pool.spec.type === "parity";
  // Parity that was built once gives nothing back while SnapRAID can't read
  // its list of the pool's files.
  if (parity && count > 0 && pool.status?.parity?.unreadable) {
    return (
      <p className="text-sm text-warning">
        {intl.formatMessage(m("storage.pool.parityUnreadable"))}
      </p>
    );
  }
  // The first parity of large disks takes a day to build.
  if (parity && count > 0 && !pool.status?.parityBuilt) {
    return (
      <p className="text-sm text-warning">{intl.formatMessage(m("storage.pool.parityUnbuilt"))}</p>
    );
  }
  return (
    <p className="text-muted-foreground text-sm">
      {intl.formatMessage(
        parity ? m("storage.pool.parityRedundancy") : m("storage.pool.redundancy"),
        { count },
      )}
    </p>
  );
}

/** When a pool fills at the pace it grows, in a sentence. */
export function ForecastLine({ pool }: { pool: Pool }) {
  const intl = useIntl();
  const forecast = pool.status?.forecast;
  if (!forecast || forecast.samples < 2) {
    return null;
  }
  const days = forecast.daysToFull;
  return (
    <p
      className={
        days !== undefined && days <= 30 ? "text-sm text-warning" : "text-muted-foreground text-sm"
      }
    >
      {days === undefined
        ? intl.formatMessage(m("storage.pool.notGrowing"))
        : intl.formatMessage(m("storage.pool.forecast"), { days })}
    </p>
  );
}

/** A pool at a glance: its health, how full it is and what it can lose. */
export function PoolCard({ pool }: { pool: Pool }) {
  const intl = useIntl();
  const s = pool.status;
  return (
    <Card>
      <CardHeader className="gap-2">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <CardTitle>
            <Link
              to={`${base}/pools/${pool.id}`}
              className="hover:underline focus-visible:focus-ring"
            >
              {pool.spec.name}
            </Link>
          </CardTitle>
          <HealthDot health={s?.health} />
        </div>
        <div className="flex flex-wrap items-center gap-2 text-muted-foreground text-sm">
          <TypeBadge type={pool.spec.type} />
          {pool.spec.layout ? <span>{layoutName(intl, pool.spec.layout)}</span> : null}
          {pool.spec.readOnly ? (
            <Badge variant="warning">
              <Lock aria-hidden="true" />
              {intl.formatMessage(m("storage.pool.readOnly"))}
            </Badge>
          ) : null}
          {pool.spec.cache ? (
            <Badge variant="info">
              <Zap aria-hidden="true" />
              {intl.formatMessage(m("storage.pool.cached"))}
            </Badge>
          ) : null}
          {pool.spec.default ? (
            <Badge variant="outline">{intl.formatMessage(m("storage.pool.default"))}</Badge>
          ) : null}
        </div>
      </CardHeader>
      <CardContent className="flex flex-col gap-2">
        {s?.sizeBytes ? (
          <UsageBar used={s.usedBytes ?? 0} size={s.sizeBytes} />
        ) : (
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("storage.pool.noSize"))}
          </p>
        )}
        <RedundancyLine pool={pool} />
        <ForecastLine pool={pool} />
      </CardContent>
    </Card>
  );
}
