import type { ComponentType, ReactNode } from "react";
import { useIntl } from "react-intl";
import { ScreenMessages } from "@/app/screens/catalog";
import { phaseOf } from "@/app/screens/resources/kinds";
import { Sparkline } from "@/design/components/charts/sparkline";
import { Badge } from "@/design/components/ui/display";
import { type Status, StatusDot } from "@/design/components/ui/states";
import { cn } from "@/lib/utils";
import { asResource, type Site } from "./api";
import { m } from "./messages";

/** The color each phase of a resource is shown in. */
export const phaseStatus: Record<string, Status> = {
  ready: "ok",
  degraded: "warning",
  failed: "error",
  pending: "pending",
  applying: "pending",
  deleting: "off",
};

/** How a site is doing, in a word and a color. */
export function SiteState({ site, hideLabel }: { site: Site; hideLabel?: boolean }) {
  const intl = useIntl();
  const phase = phaseOf(asResource(site));
  if (site.status?.suspended) {
    return (
      <StatusDot
        status="off"
        label={intl.formatMessage(m("web.state.suspended"))}
        {...(hideLabel ? { hideLabel } : {})}
      />
    );
  }
  return (
    <StatusDot
      status={phaseStatus[phase] ?? "unknown"}
      label={intl.formatMessage(m("web.state.phase"), { phase })}
      {...(hideLabel ? { hideLabel } : {})}
    />
  );
}

/** The stack a site runs on, as a badge. */
export function StackBadge({ stack, framework }: { stack: string; framework?: string }) {
  const intl = useIntl();
  return (
    <Badge variant="outline">
      {framework && framework !== "auto"
        ? intl.formatMessage(m("web.framework.name"), { framework })
        : intl.formatMessage(m("web.stack.name"), { stack })}
    </Badge>
  );
}

/**
 * Whether a site ran, hour by hour, for the last days: one bar a day,
 * colored by how much of it the site was up.
 */
export function UptimeStrip({ site, days = 30 }: { site: Site; days?: number }) {
  const intl = useIntl();
  const samples = site.status?.uptime ?? [];
  const byDay = new Map<string, { up: number; total: number }>();
  for (const s of samples) {
    const day = s.hour.slice(0, 10);
    const d = byDay.get(day) ?? { up: 0, total: 0 };
    d.up += s.up;
    d.total += s.total;
    byDay.set(day, d);
  }
  const today = new Date();
  const bars: { day: string; share: number | undefined }[] = [];
  for (let i = days - 1; i >= 0; i--) {
    const d = new Date(
      Date.UTC(today.getUTCFullYear(), today.getUTCMonth(), today.getUTCDate() - i),
    );
    const key = d.toISOString().slice(0, 10);
    const v = byDay.get(key);
    bars.push({ day: key, share: v && v.total > 0 ? v.up / v.total : undefined });
  }
  const measured = bars.filter((b) => b.share !== undefined);
  const overall =
    measured.length > 0
      ? measured.reduce((sum, b) => sum + (b.share ?? 0), 0) / measured.length
      : undefined;
  return (
    <figure className="flex flex-col gap-2">
      <div
        className="flex h-8 items-end gap-0.5"
        role="img"
        aria-label={uptimeLabel(intl, overall, days)}
      >
        {bars.map((b) => (
          <span
            key={b.day}
            title={
              b.share === undefined
                ? intl.formatMessage(m("web.uptime.dayUnknown"), { day: b.day })
                : intl.formatMessage(m("web.uptime.day"), { day: b.day, share: b.share })
            }
            className={cn(
              "h-full flex-1 rounded-sm",
              b.share === undefined
                ? "bg-muted"
                : b.share >= 0.999
                  ? "bg-success"
                  : b.share >= 0.95
                    ? "bg-warning"
                    : "bg-danger",
            )}
          />
        ))}
      </div>
      <figcaption className="text-muted-foreground text-xs">
        {uptimeLabel(intl, overall, days)}
      </figcaption>
    </figure>
  );
}

function uptimeLabel(intl: ReturnType<typeof useIntl>, share: number | undefined, days: number) {
  return share === undefined
    ? intl.formatMessage(m("web.uptime.none"), { days })
    : intl.formatMessage(m("web.uptime.summary"), { share, days });
}

/** A titled part of a screen, with its actions on the right. */
export function Section({
  title,
  description,
  actions,
  children,
}: {
  title: ReactNode;
  description?: ReactNode;
  actions?: ReactNode;
  children: ReactNode;
}) {
  return (
    <section className="flex flex-col gap-3">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="flex min-w-0 flex-col gap-0.5">
          <h2 className="font-semibold text-base">{title}</h2>
          {description ? <p className="text-muted-foreground text-sm">{description}</p> : null}
        </div>
        {actions ? <div className="flex flex-wrap gap-2">{actions}</div> : null}
      </div>
      {children}
    </section>
  );
}

/**
 * One measurement of a site: its label, the value now, a line under it
 * such as its limit, and how it went lately as a sparkline.
 */
export function Meter({
  label,
  value,
  detail,
  values,
  series = 0,
  chartLabel,
}: {
  label: ReactNode;
  value: ReactNode;
  detail?: ReactNode;
  values?: readonly (number | null)[];
  series?: number;
  chartLabel?: string;
}) {
  return (
    <div className="flex min-w-0 flex-col gap-1 rounded-lg border border-border bg-card p-4">
      <dt className="text-muted-foreground text-xs">{label}</dt>
      <dd className="flex min-w-0 flex-col gap-1">
        <span className="font-semibold text-lg tabular-nums">{value}</span>
        {detail ? <span className="text-muted-foreground text-xs">{detail}</span> : null}
        {values && values.length > 1 && chartLabel ? (
          <Sparkline values={values} series={series} height={28} label={chartLabel} />
        ) : null}
      </dd>
    </div>
  );
}

/** A label and its value, in a list of facts. */
export function Fact({ label, children }: { label: ReactNode; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-0.5">
      <dt className="text-muted-foreground text-xs">{label}</dt>
      <dd className="text-sm">{children}</dd>
    </div>
  );
}

/**
 * A screen with the panel's screen messages beside the module's, for the
 * change previews and forms the module's screens share with the panel's.
 */
export function withScreenMessages(Screen: ComponentType): ComponentType {
  return function WithScreenMessages() {
    return (
      <ScreenMessages>
        <Screen />
      </ScreenMessages>
    );
  };
}
