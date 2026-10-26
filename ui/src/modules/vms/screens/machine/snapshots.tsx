import { Link } from "@tanstack/react-router";
import { Camera, History, Trash2 } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import type { Kind } from "@/app/screens/resources/kinds";
import { When } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Badge } from "@/design/components/ui/display";
import { EmptyState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useFormat } from "@/lib/format";
import { list, type Machine, machinePath } from "../../api";
import type { Change } from "../../change";
import { m } from "../../m";
import type { RunAction } from "../../shared";

const everyWords = ["hourly", "daily", "weekly", "monthly", "yearly"] as const;

/** How often a machine's schedule takes snapshots, in words. */
export function useSchedule(machine: Machine): string {
  const intl = useIntl();
  const sch = machine.spec.snapshots;
  if (!sch?.schedule) {
    return intl.formatMessage(m("vms.snapshots.noSchedule"));
  }
  const every = everyWords.find((w) => w === sch.schedule);
  const when = every
    ? intl.formatMessage(m(`vms.snapshots.every.${every}`))
    : intl.formatMessage(m("vms.snapshots.cron"), { cron: sch.schedule });
  return sch.keepDays
    ? intl.formatMessage(m("vms.snapshots.scheduleKept"), { when, days: sch.keepDays })
    : intl.formatMessage(m("vms.snapshots.scheduleForever"), { when });
}

/** A machine's snapshots: taking one, restoring the machine to one, and deleting them. */
export function SnapshotsTab({
  kind,
  machine,
  run,
  change,
}: {
  kind: Kind;
  machine: Machine;
  run: RunAction;
  change: Change;
}) {
  const intl = useIntl();
  const f = useFormat();
  const allowed = usePermission();
  const may = (operation: string) => allowed(`${kind.name}.${operation}`);
  const snapshots = list(machine.status?.snapshots).reverse();
  const name = machine.spec.name;
  const schedule = useSchedule(machine);
  const gone = Boolean(machine.deletedAt);
  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="flex flex-wrap gap-x-2 text-muted-foreground text-sm">
          <span>{schedule}</span>
          {may("update") && !gone ? (
            <Link
              to={machinePath(machine.id)}
              search={{ tab: "settings" }}
              className="text-primary underline-offset-4 hover:underline focus-visible:focus-ring"
            >
              {intl.formatMessage(m("vms.snapshots.changeSchedule"))}
            </Link>
          ) : null}
        </p>
        {may("snapshot") ? (
          <Button onClick={() => run(kind, [machine], "snapshot")} disabled={gone}>
            <Camera aria-hidden="true" />
            {intl.formatMessage(m("vms.machine.snapshot"))}
          </Button>
        ) : null}
      </div>
      {snapshots.length === 0 ? (
        <EmptyState
          icon={Camera}
          title={intl.formatMessage(m("vms.snapshots.empty"))}
          description={intl.formatMessage(m("vms.snapshots.emptyHelp"))}
        />
      ) : (
        <Table>
          <TableCaption className="sr-only">
            {intl.formatMessage(m("vms.snapshots.caption"), { name })}
          </TableCaption>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("vms.snapshots.name"))}</TableHead>
              <TableHead>{intl.formatMessage(m("vms.snapshots.taken"))}</TableHead>
              <TableHead>{intl.formatMessage(m("vms.snapshots.expires"))}</TableHead>
              <TableHead>{intl.formatMessage(m("vms.snapshots.size"))}</TableHead>
              <TableHead className="text-end">
                <span className="sr-only">{intl.formatMessage(m("vms.machines.actions"))}</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {snapshots.map((sn) => (
              <TableRow key={sn.name}>
                <TableCell>
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="font-medium">{sn.name}</span>
                    {sn.stateful ? (
                      <Badge variant="info">
                        {intl.formatMessage(m("vms.snapshots.stateful"))}
                      </Badge>
                    ) : null}
                    {sn.scheduled ? (
                      <Badge variant="neutral">
                        {intl.formatMessage(m("vms.snapshots.scheduled"))}
                      </Badge>
                    ) : null}
                  </div>
                </TableCell>
                <TableCell>
                  <When time={sn.createdAt} />
                </TableCell>
                <TableCell>
                  {sn.expiresAt ? (
                    <When time={sn.expiresAt} />
                  ) : (
                    <span className="text-muted-foreground">
                      {intl.formatMessage(m("vms.snapshots.kept"))}
                    </span>
                  )}
                </TableCell>
                <TableCell className="tabular-nums">
                  {sn.sizeBytes ? f.bytes(sn.sizeBytes, { binary: true }) : null}
                </TableCell>
                <TableCell>
                  <div className="flex justify-end gap-1">
                    {may("restore") && !gone ? (
                      <Button
                        variant="ghost"
                        size="sm"
                        onClick={() =>
                          change.action(
                            {
                              title: intl.formatMessage(m("vms.snapshots.restoreTitle"), {
                                name,
                                snapshot: sn.name,
                              }),
                              description: intl.formatMessage(m("vms.snapshots.restoreHelp")),
                              confirmText: name,
                            },
                            kind,
                            machine,
                            "restore",
                            { snapshot: sn.name },
                          )
                        }
                      >
                        <History aria-hidden="true" />
                        {intl.formatMessage(m("vms.snapshots.restore"))}
                      </Button>
                    ) : null}
                    {may("delete_snapshot") && !gone ? (
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        aria-label={intl.formatMessage(m("vms.snapshots.delete"), {
                          snapshot: sn.name,
                        })}
                        onClick={() =>
                          change.action(
                            {
                              title: intl.formatMessage(m("vms.snapshots.deleteTitle"), {
                                name,
                                snapshot: sn.name,
                              }),
                              description: intl.formatMessage(m("vms.snapshots.deleteHelp")),
                              confirmText: sn.name,
                            },
                            kind,
                            machine,
                            "delete_snapshot",
                            { snapshot: sn.name },
                          )
                        }
                      >
                        <Trash2 aria-hidden="true" />
                      </Button>
                    ) : null}
                  </div>
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
    </div>
  );
}
