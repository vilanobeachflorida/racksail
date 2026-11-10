import { useIntl } from "react-intl";
import { Alert, Progress } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState, StatTile, StatusDot } from "@/design/components/ui/states";
import { useFormat } from "@/lib/format";
import type { ResourceContext } from "@/modules/types";
import { partsOf, type UPSSpec, type UPSStatus, useUPSReading } from "./api";
import { HomeMessages } from "./catalog";
import { m, percent } from "./parts";

/** The flags of ups.status the screen explains, in the order it lists them. */
const flagWords = [
  "OL",
  "OB",
  "LB",
  "HB",
  "RB",
  "CHRG",
  "DISCHRG",
  "BYPASS",
  "OVER",
  "TRIM",
  "BOOST",
  "OFF",
  "FSD",
] as const;

/**
 * A UPS as NUT reports it now: on line or battery power, the battery's
 * charge and runtime, the load and the voltages, and when the server shuts
 * down while the power is out.
 */
function Readings({ resource }: ResourceContext) {
  const intl = useIntl();
  const format = useFormat();
  const { spec, status } = partsOf<UPSSpec, UPSStatus>(resource);
  const reading = useUPSReading(resource.id);
  if (reading.isPending) {
    return <Skeleton className="h-40 w-full" />;
  }
  if (reading.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("home.ups.failed"))}
        error={reading.error}
        onRetry={() => void reading.refetch()}
      />
    );
  }
  const now = reading.data;
  if (!now.reachable) {
    return (
      <Alert tone="danger" title={intl.formatMessage(m("home.ups.unreachable"))}>
        {now.error ?? intl.formatMessage(m("home.ups.unreachableHelp"))}
      </Alert>
    );
  }
  const s = now.status ?? {};
  const flags = s.flags ?? [];
  const onBattery = flags.includes("OB");
  const charge = s.batteryCharge;
  return (
    <div className="flex flex-col gap-4">
      {onBattery ? (
        <Alert
          tone={flags.includes("LB") ? "danger" : "warning"}
          title={intl.formatMessage(m("home.ups.powerOut"))}
        >
          {status.shutdownAt && spec.load !== "other"
            ? intl.formatMessage(m("home.ups.shutdownAt"), {
                time: format.time(new Date(status.shutdownAt)),
              })
            : spec.load === "other"
              ? intl.formatMessage(m("home.ups.otherLoad"))
              : intl.formatMessage(m("home.ups.lowShutdown"))}
        </Alert>
      ) : null}
      {flags.includes("RB") ? (
        <Alert tone="warning">{intl.formatMessage(m("home.ups.replaceBattery"))}</Alert>
      ) : null}
      <div className="flex flex-wrap items-center gap-3">
        <StatusDot
          status={onBattery ? "warning" : "ok"}
          label={intl.formatMessage(
            onBattery ? m("home.ups.onBatteryShort") : m("home.ups.onLine"),
          )}
        />
        {flags
          .filter((f) => (flagWords as readonly string[]).includes(f) && f !== "OL" && f !== "OB")
          .map((f) => (
            <span key={f} className="rounded-md border border-border px-2 py-0.5 text-xs">
              {intl.formatMessage(m(`home.ups.flag.${f as (typeof flagWords)[number]}`))}
            </span>
          ))}
      </div>
      <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
        <StatTile
          label={intl.formatMessage(m("home.ups.charge"))}
          value={charge === undefined ? "–" : percent(intl, charge)}
          chart={
            charge === undefined ? undefined : (
              <Progress
                value={charge}
                tone={charge < 30 ? "danger" : charge < 60 ? "warning" : "success"}
                aria-label={intl.formatMessage(m("home.ups.charge"))}
              />
            )
          }
        />
        <StatTile
          label={intl.formatMessage(m("home.ups.runtime"))}
          value={s.batteryRuntime === undefined ? "–" : format.duration(s.batteryRuntime)}
        />
        <StatTile
          label={intl.formatMessage(m("home.ups.load"))}
          value={s.load === undefined ? "–" : percent(intl, s.load)}
          {...(s.nominalPower !== undefined && s.load !== undefined
            ? {
                delta: intl.formatMessage(m("home.unit.watts"), {
                  value: intl.formatNumber((s.nominalPower * s.load) / 100, {
                    maximumFractionDigits: 0,
                  }),
                }),
              }
            : {})}
        />
        <StatTile
          label={intl.formatMessage(m("home.ups.voltage"))}
          value={
            s.inputVoltage === undefined
              ? "–"
              : intl.formatMessage(m("home.unit.volts"), {
                  value: intl.formatNumber(s.inputVoltage, { maximumFractionDigits: 0 }),
                })
          }
        />
      </div>
      <dl className="grid gap-x-6 gap-y-1 text-sm sm:grid-cols-[max-content_1fr]">
        {s.manufacturer || s.model ? (
          <>
            <dt className="text-muted-foreground">{intl.formatMessage(m("home.ups.model"))}</dt>
            <dd>{[s.manufacturer, s.model].filter(Boolean).join(" ")}</dd>
          </>
        ) : null}
        {s.serial ? (
          <>
            <dt className="text-muted-foreground">{intl.formatMessage(m("home.ups.serial"))}</dt>
            <dd className="font-mono">{s.serial}</dd>
          </>
        ) : null}
        {status.lastEvent && status.lastEventAt ? (
          <>
            <dt className="text-muted-foreground">{intl.formatMessage(m("home.ups.lastEvent"))}</dt>
            <dd>
              {intl.formatMessage(m("home.ups.event"), {
                event: status.lastEvent,
                when: format.relative(new Date(status.lastEventAt)),
              })}
            </dd>
          </>
        ) : null}
      </dl>
    </div>
  );
}

export default function UPSTab(props: ResourceContext) {
  return (
    <HomeMessages>
      <Readings {...props} />
    </HomeMessages>
  );
}
