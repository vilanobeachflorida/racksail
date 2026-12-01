import { Link } from "@tanstack/react-router";
import { HardDriveUpload, Plus } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { phaseOf } from "@/app/screens/resources/kinds";
import { Button } from "@/design/components/ui/button";
import { EmptyState, StatusDot } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { joinDetails } from "@/design/words";
import { useFormat } from "@/lib/format";
import { base, type Destination, useDestinations } from "./api";
import { m } from "./ids";
import { BackupsScreen, Gate, PathText, ScreenHeader, TestDot, typeMessages } from "./parts";

/** Whether a destination's repository was made and opens with the key. */
export function DestinationState({ destination }: { destination: Destination }) {
  const intl = useIntl();
  const phase = phaseOf(destination.resource);
  const status =
    phase === "ready"
      ? "ok"
      : phase === "failed"
        ? "error"
        : phase === "degraded"
          ? "warning"
          : "pending";
  return (
    <StatusDot
      status={status}
      label={intl.formatMessage(
        phase === "ready"
          ? m("backups.dest.ready")
          : phase === "failed"
            ? m("backups.dest.failedState")
            : m("backups.dest.settingUp"),
      )}
    />
  );
}

function Destinations() {
  const intl = useIntl();
  const f = useFormat();
  const allowed = usePermission();
  const destinations = useDestinations();
  const items = [...destinations.items].sort((a, b) => a.spec.name.localeCompare(b.spec.name));
  const canCreate = allowed("backups.destination.create");
  const add = canCreate ? (
    <Button asChild>
      <Link to={`${base}/destinations/new`}>
        <Plus aria-hidden="true" />
        {intl.formatMessage(m("backups.destinations.new"))}
      </Link>
    </Button>
  ) : null;
  return (
    <Gate
      pending={destinations.pending}
      error={destinations.error}
      failed={intl.formatMessage(m("backups.destinations.failed"))}
      onRetry={() => void destinations.refetch()}
    >
      <div className="mx-auto flex max-w-6xl flex-col gap-6">
        <ScreenHeader
          title={intl.formatMessage(m("backups.destinations.title"))}
          description={intl.formatMessage(m("backups.destinations.description"))}
          back={{ to: base, label: intl.formatMessage(m("backups.overview.title")) }}
          actions={items.length > 0 ? add : null}
        />
        {items.length === 0 ? (
          <EmptyState
            icon={HardDriveUpload}
            title={intl.formatMessage(m("backups.destinations.empty"))}
            description={intl.formatMessage(m("backups.destinations.emptyHelp"))}
            action={add}
          />
        ) : (
          <Table aria-label={intl.formatMessage(m("backups.destinations.title"))}>
            <TableHeader>
              <TableRow>
                <TableHead>{intl.formatMessage(m("backups.col.destination"))}</TableHead>
                <TableHead>{intl.formatMessage(m("backups.col.state"))}</TableHead>
                <TableHead>{intl.formatMessage(m("backups.col.size"))}</TableHead>
                <TableHead>{intl.formatMessage(m("backups.col.lastBackup"))}</TableHead>
                <TableHead>{intl.formatMessage(m("backups.col.check"))}</TableHead>
                <TableHead>{intl.formatMessage(m("backups.col.test"))}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {items.map((d) => (
                <TableRow key={d.id}>
                  <TableCell>
                    <span className="flex flex-col">
                      <Link
                        to={`${base}/destinations/${d.id}`}
                        className="font-medium hover:underline focus-visible:focus-ring"
                      >
                        {d.spec.name}
                      </Link>
                      <span className="text-muted-foreground text-xs">
                        {joinDetails(intl, [
                          intl.formatMessage(typeMessages[d.spec.type]),
                          d.status?.location ? (
                            <PathText key="location" path={d.status.location} className="text-xs" />
                          ) : null,
                        ])}
                      </span>
                    </span>
                  </TableCell>
                  <TableCell>
                    <DestinationState destination={d} />
                  </TableCell>
                  <TableCell className="tabular-nums">
                    {d.status?.sizeBytes ? f.bytes(d.status.sizeBytes) : f.none}
                  </TableCell>
                  <TableCell className="tabular-nums">
                    {d.status?.lastBackup ? f.relative(new Date(d.status.lastBackup)) : f.none}
                  </TableCell>
                  <TableCell>
                    <TestDot test={d.status?.check} />
                  </TableCell>
                  <TableCell>
                    <TestDot test={d.status?.test} />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </div>
    </Gate>
  );
}

export default function BackupsDestinations() {
  return (
    <BackupsScreen>
      <Destinations />
    </BackupsScreen>
  );
}
