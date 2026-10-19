import { Link } from "@tanstack/react-router";
import { History, Undo2 } from "lucide-react";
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
import { useZoneChanges, type Zone, type ZoneChange } from "../api";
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
  const mayUndo = allowed("dns.record.update") || allowed("dns.zone.update");
  return (
    <div className="flex flex-col gap-4">
      <Card aria-labelledby="dns-changes-title">
        <CardHeader>
          <CardTitle id="dns-changes-title">{intl.formatMessage(m("dns.history.title"))}</CardTitle>
          <CardDescription>{intl.formatMessage(m("dns.history.help"))}</CardDescription>
        </CardHeader>
        <CardContent>
          {changes.isPending ? (
            <div className="flex flex-col gap-2" aria-busy="true">
              <Skeleton className="h-10 w-full" />
              <Skeleton className="h-10 w-full" />
            </div>
          ) : changes.isError ? (
            <ErrorState
              title={intl.formatMessage(m("dns.history.failed"))}
              error={changes.error}
              onRetry={() => void changes.refetch()}
            />
          ) : changes.data.length === 0 ? (
            <EmptyState
              icon={History}
              title={intl.formatMessage(m("dns.history.empty"))}
              description={intl.formatMessage(m("dns.history.emptyHelp"))}
            />
          ) : (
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
                    <span className="sr-only">{intl.formatMessage(m("dns.records.actions"))}</span>
                  </TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {changes.data.map((c) => (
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
                      {c.state === "applied" && mayUndo ? (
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
