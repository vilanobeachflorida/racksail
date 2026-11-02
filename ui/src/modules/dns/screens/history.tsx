import { Link } from "@tanstack/react-router";
import { History, Undo2 } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { useChangeTracker } from "@/app/changes/tracker";
import { usePermission } from "@/app/modules";
import { ResourceHistory } from "@/app/screens/resources/history";
import type { Resource } from "@/app/screens/resources/kinds";
import { useKinds } from "@/app/screens/resources/kinds";
import { When } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Badge } from "@/design/components/ui/display";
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
import { historyPage, useZoneChanges, type Zone, type ZoneChange } from "../api";
import { m } from "../i18n";

const stateVariant: Record<ZoneChange["state"], "success" | "danger" | "info" | "outline"> = {
  applied: "success",
  failed: "danger",
  applying: "info",
  planned: "outline",
  undone: "outline",
};

/**
 * The change sets that changed a zone's records or settings, newest
 * first, each with a way to open it and to undo it; then every version of
 * the zone's own settings.
 */
export function ZoneHistory({ zone }: { zone: Zone }) {
  const intl = useIntl();
  const allowed = usePermission();
  const tracker = useChangeTracker();
  const changes = useZoneChanges(zone.id);
  const kind = useKinds().data?.find((k) => k.name === "dns.zone");
  // As the shell has it: a change set that was applied, or failed, and
  // changed settings, which an action alone doesn't, with every
  // permission undoing it takes.
  const mayUndo = (c: ZoneChange) =>
    (c.state === "applied" || c.state === "failed") &&
    (c.undo ?? []).length > 0 &&
    (c.undo ?? []).every((p) => allowed(p));
  const rows = useMemo(
    () => (changes.data?.pages ?? []).flatMap((p) => p.changes ?? []),
    [changes.data],
  );
  // A page looks through only some of the panel's change sets, so the
  // screen reads further back until it has the rows asked for, a page's
  // worth at first and another each time older ones are asked for, or
  // there are none older.
  const [wanted, setWanted] = useState(historyPage);
  const { hasNextPage, isFetchingNextPage, isError, fetchNextPage } = changes;
  const looking = hasNextPage && !isError && rows.length < wanted;
  // A page that found nothing changes no row, so the pages read count too.
  const read = changes.data?.pages.length ?? 0;
  useEffect(() => {
    if (looking && !isFetchingNextPage && read > 0) {
      void fetchNextPage();
    }
  }, [looking, isFetchingNextPage, fetchNextPage, read]);
  const busy = (
    <div className="flex flex-col gap-2" aria-busy="true">
      <Skeleton className="h-10 w-full" />
      <Skeleton className="h-10 w-full" />
    </div>
  );
  return (
    <div className="flex flex-col gap-4">
      <Card aria-labelledby="dns-changes-title">
        <CardHeader>
          <CardTitle id="dns-changes-title">{intl.formatMessage(m("dns.history.title"))}</CardTitle>
          <CardDescription>{intl.formatMessage(m("dns.history.help"))}</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          {changes.isPending ? (
            busy
          ) : rows.length === 0 && changes.isError ? (
            <ErrorState
              title={intl.formatMessage(m("dns.history.failed"))}
              error={changes.error}
              onRetry={() => void (changes.data ? fetchNextPage() : changes.refetch())}
            />
          ) : rows.length === 0 && looking ? (
            busy
          ) : rows.length === 0 ? (
            <EmptyState
              icon={History}
              title={intl.formatMessage(m("dns.history.empty"))}
              description={intl.formatMessage(m("dns.history.emptyHelp"))}
            />
          ) : (
            <>
              <Table>
                <TableCaption className="sr-only">
                  {intl.formatMessage(m("dns.history.title"))}
                </TableCaption>
                <TableHeader>
                  <TableRow className="hover:bg-transparent">
                    <TableHead scope="col">{intl.formatMessage(m("dns.history.change"))}</TableHead>
                    <TableHead scope="col">{intl.formatMessage(m("dns.history.who"))}</TableHead>
                    <TableHead scope="col">{intl.formatMessage(m("dns.history.when"))}</TableHead>
                    <TableHead scope="col">{intl.formatMessage(m("dns.history.state"))}</TableHead>
                    <TableHead scope="col" className="text-end">
                      <span className="sr-only">
                        {intl.formatMessage(m("dns.records.actions"))}
                      </span>
                    </TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {rows.map((c) => (
                    <TableRow key={c.id}>
                      <TableCell>
                        <Link
                          to={`/changes/${c.id}`}
                          className="rounded-sm font-medium text-primary underline-offset-4 hover:underline focus-visible:focus-ring"
                        >
                          {c.title}
                        </Link>
                        <p className="text-muted-foreground text-xs">
                          {intl.formatMessage(
                            m(c.undoOf ? "dns.history.undo" : "dns.history.count"),
                            {
                              count: c.changes,
                            },
                          )}
                        </p>
                      </TableCell>
                      <TableCell>{c.actor ?? ""}</TableCell>
                      <TableCell>
                        <When time={c.createdAt} />
                      </TableCell>
                      <TableCell>
                        <Badge variant={stateVariant[c.state]}>
                          {intl.formatMessage(m("dns.history.stateName"), { state: c.state })}
                        </Badge>
                      </TableCell>
                      <TableCell className="text-end">
                        {mayUndo(c) ? (
                          <Button variant="ghost" size="sm" onClick={() => void tracker.undo(c.id)}>
                            <Undo2 aria-hidden="true" />
                            {intl.formatMessage(m("dns.history.undoAction"))}
                          </Button>
                        ) : null}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
              {changes.isError ? (
                <ErrorState
                  title={intl.formatMessage(m("dns.history.failedOlder"))}
                  error={changes.error}
                  onRetry={() => void fetchNextPage()}
                />
              ) : hasNextPage ? (
                <Button
                  variant="outline"
                  className="self-center"
                  busy={isFetchingNextPage}
                  onClick={() => setWanted(rows.length + historyPage)}
                >
                  {intl.formatMessage(m("dns.history.older"))}
                </Button>
              ) : null}
            </>
          )}
        </CardContent>
      </Card>
      {kind ? (
        <Card aria-labelledby="dns-versions-title">
          <CardHeader>
            <CardTitle id="dns-versions-title">
              {intl.formatMessage(m("dns.history.versions"))}
            </CardTitle>
          </CardHeader>
          <CardContent>
            <ResourceHistory kind={kind} resource={zone as unknown as Resource} />
          </CardContent>
        </Card>
      ) : null}
    </div>
  );
}
