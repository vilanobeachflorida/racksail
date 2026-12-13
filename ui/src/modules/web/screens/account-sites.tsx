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
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useFormat } from "@/lib/format";
import type { ResourceContext } from "../../types";
import { useAccountUsage } from "../api";
import { WebMessages } from "../catalog";
import { m } from "../messages";
import { Section } from "../parts";
import { Meter } from "./meter";

/**
 * An account's sites side by side: what each uses now, next to what the
 * account's processes use together and the account's limits.
 */
function AccountSites({ resource }: ResourceContext) {
  const intl = useIntl();
  const format = useFormat();
  const allowed = usePermission();
  const usage = useAccountUsage(resource.id);
  if (usage.isPending) {
    return <Skeleton className="h-48 w-full" />;
  }
  if (usage.isError || !usage.data) {
    return (
      <ErrorState
        title={intl.formatMessage(m("web.account.failed"))}
        error={usage.error}
        onRetry={() => void usage.refetch()}
      />
    );
  }
  const u = usage.data;
  const sites = u.sites ?? [];
  const add = allowed("web.site.create") ? (
    <Button asChild variant="outline">
      <Link to="/web/sites/new">{intl.formatMessage(m("web.sites.add"))}</Link>
    </Button>
  ) : null;
  if (sites.length === 0) {
    return (
      <EmptyState
        icon={Globe}
        title={intl.formatMessage(m("web.account.none"))}
        description={intl.formatMessage(m("web.account.noneHelp"))}
        action={add}
      />
    );
  }
  return (
    <div className="flex flex-col gap-6">
      <Section
        title={intl.formatMessage(m("web.account.together"))}
        description={intl.formatMessage(m("web.account.togetherHelp"), {
          when: format.time(new Date(u.at)),
        })}
      >
        <dl className="grid grid-cols-2 gap-3 lg:grid-cols-3">
          <Meter
            label={intl.formatMessage(m("web.overview.memory"))}
            value={format.bytes(u.memoryBytes, { binary: true })}
            detail={
              u.memoryMax
                ? intl.formatMessage(m("web.overview.of"), {
                    limit: format.bytes(u.memoryMax, { binary: true }),
                  })
                : intl.formatMessage(m("web.account.noLimit"))
            }
          />
          <Meter
            label={intl.formatMessage(m("web.account.cpuLimit"))}
            value={
              u.cpuPercent
                ? format.percent(u.cpuPercent / 100, 0)
                : intl.formatMessage(m("web.account.unlimited"))
            }
            detail={intl.formatMessage(m("web.overview.cpuHelp"))}
          />
          <Meter
            label={intl.formatMessage(m("web.account.tasks"))}
            value={format.number(u.tasks)}
          />
        </dl>
      </Section>
      <Section title={intl.formatMessage(m("web.account.sites"))}>
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("web.account.site"))}</TableHead>
              <TableHead className="text-end">
                {intl.formatMessage(m("web.overview.memory"))}
              </TableHead>
              <TableHead className="text-end">
                {intl.formatMessage(m("web.account.processes"))}
              </TableHead>
              <TableHead className="text-end">
                {intl.formatMessage(m("web.account.files"))}
              </TableHead>
              <TableHead className="text-end">
                {intl.formatMessage(m("web.overview.requests"))}
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {sites.map((s) => (
              <TableRow key={s.site}>
                <TableCell>
                  <Link to={`/web/sites/${s.site}`} className="flex flex-col hover:underline">
                    <span className="font-medium">{s.name}</span>
                    {s.domain ? (
                      <span className="text-muted-foreground text-xs">{s.domain}</span>
                    ) : null}
                  </Link>
                </TableCell>
                <TableCell className="text-end tabular-nums">
                  {format.bytes(s.usage.memoryBytes, { binary: true })}
                </TableCell>
                <TableCell className="text-end tabular-nums">
                  {s.usage.units === 0
                    ? intl.formatMessage(m("web.overview.nothingRuns"))
                    : intl.formatMessage(m("web.overview.units"), {
                        running: s.usage.running,
                        sleeping: s.usage.sleeping,
                        units: s.usage.units,
                      })}
                </TableCell>
                <TableCell className="text-end tabular-nums">
                  {format.bytes(s.usage.diskBytes)}
                </TableCell>
                <TableCell className="text-end tabular-nums">
                  {format.compact(s.usage.requests)}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </Section>
    </div>
  );
}

/** The tab, with the module's screens' words, which the panel's detail screen hasn't loaded. */
export default function AccountSitesTab(context: ResourceContext) {
  return (
    <WebMessages>
      <AccountSites {...context} />
    </WebMessages>
  );
}
