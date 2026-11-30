import { Link } from "@tanstack/react-router";
import { Settings2 } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState, StatusDot } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { paths, type SensorReading, type SensorState, useSensors } from "./api";
import { HomeMessages } from "./catalog";
import { m, pastLimit, sensorValue } from "./parts";

/** The readings by chip, in the order lm-sensors lists them. */
function byChip(readings: readonly SensorReading[]): [string, SensorReading[]][] {
  const out = new Map<string, SensorReading[]>();
  for (const r of readings) {
    out.set(r.chip, [...(out.get(r.chip) ?? []), r]);
  }
  return [...out];
}

/**
 * The server's hardware sensors now: temperatures, fans, voltages and
 * power by chip, with the limits the chips report and the alerts set on
 * them.
 */
function Readings() {
  const intl = useIntl();
  const allowed = usePermission();
  const sensors = useSensors();
  if (sensors.isPending) {
    return <Skeleton className="h-48 w-full" />;
  }
  if (sensors.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("home.sensors.failed"))}
        error={sensors.error}
        onRetry={() => void sensors.refetch()}
      />
    );
  }
  const view = sensors.data;
  if (!view.setUp) {
    return (
      <EmptyState
        title={intl.formatMessage(m("home.sensors.notSetUp"))}
        description={intl.formatMessage(m("home.sensors.notSetUpHelp"))}
        action={
          allowed("home.sensors.create") ? (
            <Button asChild>
              <Link to={paths.sensorSettings}>{intl.formatMessage(m("home.sensors.setUp"))}</Link>
            </Button>
          ) : undefined
        }
      />
    );
  }
  const alerting: readonly SensorState[] = view.alerting ?? [];
  const readings = view.readings ?? [];
  return (
    <div className="flex flex-col gap-4">
      {!view.installed ? (
        <Alert tone="info">{intl.formatMessage(m("home.sensors.installing"))}</Alert>
      ) : null}
      {alerting.map((a) => (
        <Alert key={`${a.chip}/${a.label}`} tone="warning">
          {intl.formatMessage(m("home.sensors.past"), {
            sensor: a.label,
            value: sensorValue(intl, a.type, a.value),
            limit: sensorValue(intl, a.type, a.limit),
          })}
        </Alert>
      ))}
      {view.installed && readings.length === 0 ? (
        <EmptyState
          title={intl.formatMessage(m("home.sensors.none"))}
          description={intl.formatMessage(m("home.sensors.noneHelp"))}
        />
      ) : null}
      {byChip(readings).map(([chip, rows]) => (
        <section key={chip} aria-label={chip} className="flex flex-col gap-2">
          <h2 className="font-medium text-sm">
            {chip}
            {rows[0]?.adapter ? (
              <span className="ms-2 text-muted-foreground">{rows[0].adapter}</span>
            ) : null}
          </h2>
          <Table aria-label={chip}>
            <TableHeader>
              <TableRow>
                <TableHead>{intl.formatMessage(m("home.sensors.sensor"))}</TableHead>
                <TableHead>{intl.formatMessage(m("home.sensors.value"))}</TableHead>
                <TableHead>{intl.formatMessage(m("home.sensors.limits"))}</TableHead>
                <TableHead>{intl.formatMessage(m("home.sensors.state"))}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((r) => {
                const alert = alerting.some((a) => a.chip === r.chip && a.label === r.label);
                const limits = [
                  r.min === undefined
                    ? null
                    : intl.formatMessage(m("home.sensors.min"), {
                        value: sensorValue(intl, r.type, r.min),
                      }),
                  r.max === undefined
                    ? null
                    : intl.formatMessage(m("home.sensors.max"), {
                        value: sensorValue(intl, r.type, r.max),
                      }),
                  r.critical === undefined
                    ? null
                    : intl.formatMessage(m("home.sensors.critical"), {
                        value: sensorValue(intl, r.type, r.critical),
                      }),
                ].filter((limit): limit is string => limit !== null);
                const past = alert || pastLimit(r);
                return (
                  <TableRow key={`${r.chip}/${r.label}`}>
                    <TableCell>{r.label}</TableCell>
                    <TableCell className="tabular-nums">
                      {sensorValue(intl, r.type, r.value)}
                    </TableCell>
                    <TableCell className="text-muted-foreground text-xs">
                      {intl.formatList(limits, { type: "unit" })}
                    </TableCell>
                    <TableCell>
                      <StatusDot
                        status={past ? "warning" : "ok"}
                        label={intl.formatMessage(
                          past ? m("home.sensors.pastShort") : m("home.sensors.fine"),
                        )}
                      />
                    </TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        </section>
      ))}
    </div>
  );
}

/**
 * The sensors screen's title, which shows while the readings load or
 * fail too. Until the sensors are set up, the screen's one step is
 * setting them up, so the link to their settings waits until then.
 */
function SensorsHeader() {
  const intl = useIntl();
  const sensors = useSensors();
  return (
    <header className="flex flex-wrap items-center justify-between gap-2">
      <div className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(m("home.sensors.title"))}</h1>
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("home.sensors.lead"))}
        </p>
      </div>
      {sensors.data?.setUp ? (
        <Button asChild variant="outline" size="sm">
          <Link to={paths.sensorSettings}>
            <Settings2 aria-hidden="true" />
            {intl.formatMessage(m("home.sensors.settings"))}
          </Link>
        </Button>
      ) : null}
    </header>
  );
}

/** The sensors screen, from the module's rail. */
export default function SensorsScreen() {
  return (
    <HomeMessages>
      <div className="flex flex-col gap-4">
        <SensorsHeader />
        <Readings />
      </div>
    </HomeMessages>
  );
}

/** The readings on the sensor settings' own screen. */
export function SensorsTab() {
  return (
    <HomeMessages>
      <Readings />
    </HomeMessages>
  );
}
