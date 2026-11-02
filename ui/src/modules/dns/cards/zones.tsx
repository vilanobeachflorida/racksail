import { Link } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState, StatusDot } from "@/design/components/ui/states";
import { useZones } from "../api";
import { DnsMessages } from "../i18n";
import { m } from "../ids";
import { zoneHealth } from "../model";

/** How many zones needing a look the card lists. */
const shown = 4;

/**
 * The home screen's view of DNS: how many zones there are, how many are
 * signed, and those that need a look, such as one whose new DS record
 * waits at the registrar. Its words load with the module's screens', so
 * they stay out of what the shell loads first.
 */
export default function ZonesCard() {
  return (
    <DnsMessages fallback={<CardSkeleton />}>
      <Zones />
    </DnsMessages>
  );
}

function CardSkeleton() {
  return (
    <Card aria-busy className="h-full">
      <CardContent className="flex flex-col gap-3 pt-6">
        <Skeleton className="h-5 w-2/3" />
        <Skeleton className="h-5 w-1/2" />
      </CardContent>
    </Card>
  );
}

function Zones() {
  const intl = useIntl();
  const zones = useZones();
  const list = (zones.data ?? []).filter((z) => !z.deletedAt);
  const signed = list.filter((z) => z.status?.dnssec?.signed).length;
  const attention = list.filter((z) => {
    const health = zoneHealth(z);
    return health === "error" || health === "warning";
  });
  return (
    <Card aria-labelledby="dns-card-title" aria-busy={zones.isPending} className="h-full">
      <CardHeader>
        <CardTitle id="dns-card-title">{intl.formatMessage(m("dns.name"))}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {zones.isPending ? (
          <>
            <Skeleton className="h-5 w-2/3" />
            <Skeleton className="h-5 w-1/2" />
          </>
        ) : zones.isError ? (
          <ErrorState
            title={intl.formatMessage(m("dns.card.failed"))}
            error={zones.error}
            onRetry={() => void zones.refetch()}
          />
        ) : list.length === 0 ? (
          <p className="text-muted-foreground text-sm">{intl.formatMessage(m("dns.card.empty"))}</p>
        ) : (
          <>
            <p className="text-sm">
              {intl.formatMessage(m("dns.card.summary"), { zones: list.length, signed })}
            </p>
            {attention.length === 0 ? (
              <StatusDot status="ok" label={intl.formatMessage(m("dns.card.allWell"))} />
            ) : (
              <ul className="flex flex-col gap-2">
                {attention.slice(0, shown).map((z) => (
                  <li key={z.id} className="flex min-w-0 flex-col">
                    <Link
                      to={`/dns/zones/${z.id}`}
                      className="truncate rounded-sm font-medium text-primary underline-offset-4 hover:underline focus-visible:focus-ring"
                      translate="no"
                    >
                      {z.spec.name}
                    </Link>
                    <StatusDot
                      status={zoneHealth(z) === "error" ? "error" : "warning"}
                      label={intl.formatMessage(m("dns.card.problem"), {
                        problem: z.status?.dnssec?.waiting
                          ? "ds"
                          : z.status?.phase === "failed"
                            ? "failed"
                            : "degraded",
                      })}
                    />
                  </li>
                ))}
                {attention.length > shown ? (
                  <li className="text-muted-foreground text-sm">
                    {intl.formatMessage(m("dns.card.more"), { count: attention.length - shown })}
                  </li>
                ) : null}
              </ul>
            )}
          </>
        )}
      </CardContent>
      <CardFooter>
        <Link
          to="/dns"
          className="rounded-sm text-primary text-sm underline-offset-4 hover:underline focus-visible:focus-ring"
        >
          {intl.formatMessage(m("dns.card.open"))}
        </Link>
      </CardFooter>
    </Card>
  );
}
