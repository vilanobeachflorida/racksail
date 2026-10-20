import { Link } from "@tanstack/react-router";
import { type ReactNode, useEffect, useId, useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { useSession } from "@/app/identity/session";
import { usePermission } from "@/app/modules";
import { type Kind, useKinds } from "@/app/screens/resources/kinds";
import { Sparkline } from "@/design/components/charts/sparkline";
import { Checkbox, Switch } from "@/design/components/ui/choice";
import { Badge, Progress } from "@/design/components/ui/display";
import { Label } from "@/design/components/ui/field";
import { type Status, StatusDot } from "@/design/components/ui/states";
import { type Formatters, useFormat } from "@/lib/format";
import {
  type Customer,
  type CustomerState,
  customerState,
  type DayValue,
  type Unit,
  type UsageLine,
} from "./api";
import { m } from "./ids";

const stateStatus: Record<CustomerState, Status> = {
  active: "ok",
  suspended: "warning",
  terminated: "error",
};

/** Where an account is in its life as a customer, as a dot with its name. */
export function StateBadge({ state }: { state: CustomerState }) {
  const intl = useIntl();
  return (
    <StatusDot
      status={stateStatus[state] ?? "unknown"}
      label={intl.formatMessage(m("hosting.state"), { state })}
    />
  );
}

/** Where an account is as a customer, and whether it is slowed down. */
export function CustomerStateBadges({ customer }: { customer: Customer }) {
  const intl = useIntl();
  return (
    <span className="flex flex-wrap items-center gap-2">
      <StateBadge state={customerState(customer)} />
      {customer.spec.throttle ? (
        <Badge variant="outline">{intl.formatMessage(m("hosting.customer.throttledBadge"))}</Badge>
      ) : null}
    </span>
  );
}

const levelStatus: Record<string, Status> = { ok: "ok", warning: "warning", over: "error" };

/** The words of a meter: what it is called and what it counts. */
export interface MeterWords {
  title: (meter: string, given?: string) => string;
  description: (meter: string, given?: string) => string;
}

/**
 * Names meters in the panel's words for those it knows, and as the module
 * that measures one calls it otherwise, or by its name when nobody says.
 */
export function useMeterWords(): MeterWords {
  const intl = useIntl();
  return useMemo(() => {
    const word = (id: string, given: string) =>
      id in intl.messages ? intl.formatMessage({ id }) : given;
    return {
      title: (meter, given) => word(`hosting.meters.${meter}.title`, given || meter),
      description: (meter, given) => word(`hosting.meters.${meter}.description`, given ?? ""),
    };
  }, [intl]);
}

/** A usage value in its meter's unit, as people read it. */
export function formatAmount(f: Formatters, value: number, unit: Unit | string): string {
  switch (unit) {
    case "bytes":
      return f.bytes(value, { binary: true });
    case "bytes-per-month":
      return f.bytes(value, { binary: true });
    default:
      return f.number(value);
  }
}

/** What a meter's amounts are per, which their messages say: an hour, a month, or nothing. */
export function perOf(unit: Unit | string): "hour" | "month" | "none" {
  return unit === "per-hour" ? "hour" : unit === "bytes-per-month" ? "month" : "none";
}

/**
 * The highest value of each of the last days, oldest first, ending today
 * in UTC, as the server keeps them; null for a day nothing was measured.
 */
export function dailyValues(
  history: readonly DayValue[] | null | undefined,
  days: number,
  today: Date = new Date(),
): (number | null)[] {
  const byDay = new Map((history ?? []).map((d) => [d.day, d.value]));
  const out: (number | null)[] = [];
  const end = Date.UTC(today.getUTCFullYear(), today.getUTCMonth(), today.getUTCDate());
  for (let i = days - 1; i >= 0; i--) {
    const day = new Date(end - i * 86_400_000).toISOString().slice(0, 10);
    out.push(byDay.get(day) ?? null);
  }
  return out;
}

/** One meter of an account: what it uses, its limit, how close it is, and its trend. */
export function UsageRow({
  line,
  trend,
}: {
  line: UsageLine;
  /** The highest value of each of the last days, oldest first. */
  trend?: readonly (number | null)[];
}) {
  const intl = useIntl();
  const f = useFormat();
  const title = useMeterWords().title(line.meter, line.title);
  const used = formatAmount(f, line.value, line.unit);
  const limit = line.limit === undefined ? null : formatAmount(f, line.limit, line.unit);
  const percent = Math.min(100, line.percent ?? 0);
  const per = perOf(line.unit);
  // A trend needs two days to be one.
  const measured = (trend ?? []).filter((v) => v !== null).length;
  return (
    <li className="flex flex-col gap-1.5">
      <div className="flex items-baseline justify-between gap-3">
        <span className="font-medium text-sm">{title}</span>
        <span className="text-muted-foreground text-sm tabular-nums">
          {limit === null
            ? intl.formatMessage(m("hosting.usage.noLimit"), { used, per })
            : intl.formatMessage(m("hosting.usage.ofLimit"), { used, limit, per })}
        </span>
      </div>
      {limit === null && measured < 2 ? null : (
        <div className="flex items-center gap-3">
          {limit === null ? (
            <span className="flex-1" />
          ) : (
            <Progress
              value={percent}
              className="flex-1"
              aria-label={intl.formatMessage(m("hosting.usage.share"), {
                what: title,
                percent: line.percent ?? 0,
              })}
            />
          )}
          {trend && measured >= 2 ? (
            <Sparkline
              className="w-28 shrink-0"
              height={24}
              values={trend}
              label={intl.formatMessage(m("hosting.usage.trend"), {
                what: title,
                days: trend.length,
                used,
              })}
            />
          ) : null}
          {limit === null ? null : (
            <StatusDot
              status={levelStatus[line.level] ?? "unknown"}
              label={intl.formatMessage(m("hosting.level"), { level: line.level })}
            />
          )}
        </div>
      )}
    </li>
  );
}

/**
 * An account's usage of every meter it has a limit on or was measured on,
 * with each meter's trend over the days its history covers.
 */
export function UsageList({
  lines,
  history,
  days = 30,
}: {
  lines: readonly UsageLine[];
  /** The highest value of each day, by meter. */
  history?: Readonly<Record<string, readonly DayValue[] | null>>;
  days?: number;
}) {
  const intl = useIntl();
  if (lines.length === 0) {
    return (
      <p className="text-muted-foreground text-sm">{intl.formatMessage(m("hosting.usage.none"))}</p>
    );
  }
  return (
    <ul className="flex flex-col gap-4">
      {lines.map((line) => (
        <UsageRow
          key={line.meter}
          line={line}
          {...(history ? { trend: dailyValues(history[line.meter], days) } : {})}
        />
      ))}
    </ul>
  );
}

/** The kind of the module's resources of a name, once the kinds are loaded. */
export function useHostingKind(name: string): Kind | undefined {
  const kinds = useKinds();
  return kinds.data?.find((k) => k.name === name);
}

/** A link to a customer's own screen. */
export function CustomerLink({ id, children }: { id: string; children: ReactNode }) {
  return (
    <Link
      to="/hosting/customers/$customerId"
      params={{ customerId: id }}
      className="font-medium underline-offset-4 hover:underline focus-visible:focus-ring"
    >
      {children}
    </Link>
  );
}

/**
 * A value once it stopped changing for a moment, so what follows it, such
 * as a preview, isn't asked for again at every key someone types.
 */
export function useSettled<T>(value: T, ms = 400): T {
  const [settled, setSettled] = useState(value);
  const key = JSON.stringify(value);
  // biome-ignore lint/correctness/useExhaustiveDependencies: key changes when the value does
  useEffect(() => {
    const timer = setTimeout(() => setSettled(value), ms);
    return () => clearTimeout(timer);
  }, [key, ms]);
  return settled;
}

/** A section of a screen, with a heading and what it holds. */
export function Section({
  title,
  description,
  actions,
  children,
}: {
  title: string;
  description?: string;
  actions?: ReactNode;
  children: ReactNode;
}) {
  return (
    <section className="flex flex-col gap-4 rounded-lg border border-border bg-card p-5">
      <header className="flex flex-wrap items-start justify-between gap-3">
        <div className="flex flex-col gap-1">
          <h2 className="font-semibold text-base">{title}</h2>
          {description ? <p className="text-muted-foreground text-sm">{description}</p> : null}
        </div>
        {actions ? <div className="flex flex-wrap gap-2">{actions}</div> : null}
      </header>
      {children}
    </section>
  );
}

/** A switch with its label beside it. */
export function LabelledSwitch({
  checked,
  onCheckedChange,
  disabled,
  children,
}: {
  checked: boolean;
  onCheckedChange: (checked: boolean) => void;
  disabled?: boolean;
  children: ReactNode;
}) {
  const id = useId();
  return (
    <div className="flex items-center gap-3">
      <Switch id={id} checked={checked} disabled={disabled} onCheckedChange={onCheckedChange} />
      <Label htmlFor={id} className="font-normal">
        {children}
      </Label>
    </div>
  );
}

/** A checkbox with its label beside it. */
export function LabelledCheckbox({
  checked,
  onCheckedChange,
  children,
}: {
  checked: boolean;
  onCheckedChange: (checked: boolean) => void;
  children: ReactNode;
}) {
  const id = useId();
  return (
    <div className="flex items-center gap-2">
      <Checkbox id={id} checked={checked} onCheckedChange={(v) => onCheckedChange(v === true)} />
      <Label htmlFor={id} className="font-normal">
        {children}
      </Label>
    </div>
  );
}

/** A label and its value, in a definition list. */
export function Fact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-0.5">
      <dt className="text-muted-foreground text-xs">{label}</dt>
      <dd className="text-sm">{children}</dd>
    </div>
  );
}

/**
 * Whether the person is one of the server's admins, who give resellers
 * what they may sell and remove them. A reseller's own people hold the
 * same permissions on their reseller, so their home says who they are.
 */
export function useServerAdmin(): boolean {
  const can = usePermission();
  const { session } = useSession();
  return session?.user.home?.level !== "reseller" && can("hosting.reseller.create");
}
