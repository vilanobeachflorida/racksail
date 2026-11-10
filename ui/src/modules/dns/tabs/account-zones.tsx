import { Link } from "@tanstack/react-router";
import { Globe } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import type { ResourceContext } from "@/modules/types";
import { useZones } from "../api";
import { DnsPart, m } from "../i18n";
import { SigningBadge, ZoneState } from "../parts";

/** The zones of an account. */
function AccountZones({ resource }: ResourceContext) {
  const intl = useIntl();
  const allowed = usePermission();
  const zones = useZones();
  if (zones.isPending) {
    return <Skeleton className="h-32 w-full" />;
  }
  if (zones.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("dns.zones.failed"))}
        error={zones.error}
        onRetry={() => void zones.refetch()}
      />
    );
  }
  const list = zones.data.filter(
    (z) => !z.deletedAt && z.scope.level === "account" && z.scope.id === resource.id,
  );
  if (list.length === 0) {
    return (
      <EmptyState
        icon={Globe}
        title={intl.formatMessage(m("dns.account.empty"))}
        description={intl.formatMessage(m("dns.account.emptyHelp"))}
        {...(allowed("dns.zone.create")
          ? {
              action: (
                <Button variant="outline" asChild>
                  <Link to="/dns/zones/new" search={{ owner: `account:${resource.id}` }}>
                    {intl.formatMessage(m("dns.zones.add"))}
                  </Link>
                </Button>
              ),
            }
          : {})}
      />
    );
  }
  return (
    <Table>
      <TableCaption className="sr-only">
        {intl.formatMessage(m("dns.account.caption"))}
      </TableCaption>
      <TableHeader>
        <TableRow className="hover:bg-transparent">
          <TableHead scope="col">{intl.formatMessage(m("dns.zones.columnZone"))}</TableHead>
          <TableHead scope="col">{intl.formatMessage(m("dns.zones.columnRecords"))}</TableHead>
          <TableHead scope="col">{intl.formatMessage(m("dns.zones.columnDnssec"))}</TableHead>
          <TableHead scope="col">{intl.formatMessage(m("dns.zones.columnState"))}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {list.map((z) => (
          <TableRow key={z.id}>
            <TableCell>
              <Link
                to={`/dns/zones/${z.id}`}
                className="rounded-sm font-medium text-primary underline-offset-4 hover:underline focus-visible:focus-ring"
                translate="no"
              >
                {z.spec.name}
              </Link>
            </TableCell>
            <TableCell>{intl.formatNumber(z.status?.records ?? 0)}</TableCell>
            <TableCell>
              <SigningBadge zone={z} />
            </TableCell>
            <TableCell>
              <ZoneState zone={z} />
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}

/** The account's zones, on the account's own screen. */
export default function AccountZonesTab(props: ResourceContext) {
  return (
    <DnsPart>
      <AccountZones {...props} />
    </DnsPart>
  );
}
