import { Link } from "@tanstack/react-router";
import { ArrowLeft } from "lucide-react";
import type { ReactNode } from "react";
import { type MessageDescriptor, useIntl } from "react-intl";
import { isOn, useModuleStates } from "@/app/modules";
import { ScreenMessages, ScreenSkeleton } from "@/app/screens/catalog";
import { ModuleOff } from "@/app/screens/resources/layout";
import { Badge, Progress } from "@/design/components/ui/display";
import { ErrorState, StatusDot } from "@/design/components/ui/states";
import { ApiError } from "@/lib/api/client";
import { useFormat } from "@/lib/format";
import { cn } from "@/lib/utils";
import { StorageMessages } from "./catalog";
import { type Health, healthStatus, type PoolType } from "./data";
import { m } from "./ids";

/** Where the module's screens are. */
export const base = "/storage";

/** A screen of the module, with the panel's screens' words and the module's own. */
export function StorageScreen({ children }: { children: ReactNode }) {
  return (
    <ScreenMessages>
      <StorageMessages>{children}</StorageMessages>
    </ScreenMessages>
  );
}

/** A screen's heading, what it is for, and what can be done from it. */
export function ScreenHeader({
  title,
  description,
  actions,
  back,
  badges,
}: {
  title: ReactNode;
  description?: ReactNode;
  actions?: ReactNode;
  /** The screen to go back to, with its name. */
  back?: { to: string; label: string };
  badges?: ReactNode;
}) {
  return (
    <div className="flex flex-col gap-3">
      {back ? (
        <Link
          activeOptions={{ exact: true }}
          to={back.to}
          className="inline-flex w-fit items-center gap-1 text-muted-foreground text-sm hover:text-foreground focus-visible:focus-ring"
        >
          <ArrowLeft className="size-4 rtl:rotate-180" aria-hidden="true" />
          {back.label}
        </Link>
      ) : null}
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="flex min-w-0 flex-col gap-1">
          <div className="flex flex-wrap items-center gap-2">
            <h1 className="font-semibold text-2xl">{title}</h1>
            {badges}
          </div>
          {description ? <p className="text-muted-foreground">{description}</p> : null}
        </div>
        {actions ? <div className="flex flex-wrap gap-2">{actions}</div> : null}
      </div>
    </div>
  );
}

/**
 * What a screen shows before its data: the module being off, the data
 * loading, or why it didn't load.
 */
export function Gate({
  pending,
  error,
  failed,
  onRetry,
  children,
}: {
  pending: boolean;
  error: unknown;
  /** What failed to load, in a few words. */
  failed: string;
  onRetry?: () => void;
  children: ReactNode;
}) {
  const states = useModuleStates();
  const off =
    !isOn(states, "storage") || (error instanceof ApiError && error.code === "storage.not_started");
  if (off) {
    return <ModuleOff module="storage" />;
  }
  if (error) {
    return (
      <div className="mx-auto max-w-3xl">
        <ErrorState
          title={failed}
          error={error}
          headingLevel={1}
          {...(onRetry ? { onRetry } : {})}
        />
      </div>
    );
  }
  if (pending) {
    return <ScreenSkeleton />;
  }
  return <>{children}</>;
}

export const healthMessages: Record<Health, MessageDescriptor> = {
  healthy: m("storage.health.healthy"),
  warning: m("storage.health.warning"),
  degraded: m("storage.health.degraded"),
  failing: m("storage.health.failing"),
  unknown: m("storage.health.unknown"),
};

/** A disk's or pool's health, as a dot with its word. */
export function HealthDot({
  health,
  className,
}: {
  health: Health | undefined;
  className?: string;
}) {
  const intl = useIntl();
  return (
    <StatusDot
      status={healthStatus(health)}
      label={intl.formatMessage(healthMessages[health ?? "unknown"])}
      {...(className ? { className } : {})}
    />
  );
}

export const typeMessages: Record<PoolType, MessageDescriptor> = {
  btrfs: m("storage.type.btrfs"),
  mdadm: m("storage.type.mdadm"),
  zfs: m("storage.type.zfs"),
  parity: m("storage.type.parity"),
};

export const typeHelp: Record<PoolType, MessageDescriptor> = {
  btrfs: m("storage.type.btrfs.help"),
  mdadm: m("storage.type.mdadm.help"),
  zfs: m("storage.type.zfs.help"),
  parity: m("storage.type.parity.help"),
};

export function TypeBadge({ type }: { type: PoolType }) {
  const intl = useIntl();
  return <Badge variant="outline">{intl.formatMessage(typeMessages[type])}</Badge>;
}

export const layoutMessages: Record<string, MessageDescriptor> = {
  single: m("storage.layout.single"),
  raid1: m("storage.layout.raid1"),
  raid1c3: m("storage.layout.raid1c3"),
  raid10: m("storage.layout.raid10"),
  raid5: m("storage.layout.raid5"),
  raid6: m("storage.layout.raid6"),
  mirror: m("storage.layout.mirror"),
  raidz1: m("storage.layout.raidz1"),
  raidz2: m("storage.layout.raidz2"),
  raidz3: m("storage.layout.raidz3"),
};

export const layoutHelp: Record<string, MessageDescriptor> = {
  single: m("storage.layout.single.help"),
  raid1: m("storage.layout.raid1.help"),
  raid1c3: m("storage.layout.raid1c3.help"),
  raid10: m("storage.layout.raid10.help"),
  raid5: m("storage.layout.raid5.help"),
  raid6: m("storage.layout.raid6.help"),
  mirror: m("storage.layout.mirror.help"),
  raidz1: m("storage.layout.raidz1.help"),
  raidz2: m("storage.layout.raidz2.help"),
  raidz3: m("storage.layout.raidz3.help"),
};

/** A layout's name, or the word the server uses when the catalog has none. */
export function layoutName(intl: ReturnType<typeof useIntl>, layout: string | undefined): string {
  if (!layout) {
    return "";
  }
  const message = layoutMessages[layout];
  return message ? intl.formatMessage(message) : layout;
}

/** How full something is: a bar, with what is used of how much in words. */
export function UsageBar({
  used,
  size,
  className,
}: {
  used: number;
  size: number;
  className?: string;
}) {
  const intl = useIntl();
  const f = useFormat();
  const share = size > 0 ? Math.min(1, used / size) : 0;
  const tone = share >= 0.9 ? "danger" : share >= 0.8 ? "warning" : "accent";
  const text = intl.formatMessage(m("storage.usage.of"), {
    used: f.bytes(used),
    size: f.bytes(size),
    percent: f.percent(share, 0),
  });
  return (
    <div className={cn("flex flex-col gap-1", className)}>
      <Progress value={share * 100} tone={tone} aria-label={text} />
      <p className="text-muted-foreground text-xs tabular-nums">{text}</p>
    </div>
  );
}

const diskProblems: Record<string, MessageDescriptor> = {
  smart_failed: m("storage.problem.smart_failed"),
  self_test_failed: m("storage.problem.self_test_failed"),
  reallocated_sectors: m("storage.problem.reallocated_sectors"),
  pending_sectors: m("storage.problem.pending_sectors"),
  temperature: m("storage.problem.temperature"),
  temperature_critical: m("storage.problem.temperature_critical"),
  media_errors: m("storage.problem.media_errors"),
  worn: m("storage.problem.worn"),
  nvme_critical_warning: m("storage.problem.nvme_critical_warning"),
  attribute_failing: m("storage.problem.attribute_failing"),
  attribute_failed_in_past: m("storage.problem.attribute_failed_in_past"),
  burn_in_failed: m("storage.problem.burn_in_failed"),
  no_smart: m("storage.problem.no_smart"),
  missing: m("storage.problem.missing"),
};

const poolProblems: Record<string, MessageDescriptor> = {
  degraded: m("storage.problem.degraded"),
  disks_missing: m("storage.problem.disks_missing"),
  faulted: m("storage.problem.faulted"),
  data_errors: m("storage.problem.data_errors"),
  scrub_errors: m("storage.problem.scrub_errors"),
  scrub_failed: m("storage.problem.scrub_failed"),
  balance_failed: m("storage.problem.balance_failed"),
  remove_failed: m("storage.problem.remove_failed"),
  mixed_profiles: m("storage.problem.mixed_profiles"),
  mover_failed: m("storage.problem.mover_failed"),
  cache_draining: m("storage.problem.cache_draining"),
  cache_unreadable: m("storage.problem.cache_unreadable"),
  parity_errors: m("storage.problem.parity_errors"),
  sync_failed: m("storage.problem.sync_failed"),
  parity_full: m("storage.problem.parity_full"),
  parity_unreadable: m("storage.problem.parity_unreadable"),
  rebuild_waiting: m("storage.problem.rebuild_waiting"),
  not_mounted: m("storage.problem.not_mounted"),
  nearly_full: m("storage.problem.nearly_full"),
  read_only: m("storage.problem.read_only"),
};

/** What a disk or pool reports wrong, a sentence each. */
export function ProblemList({
  problems,
  of,
}: {
  problems: readonly string[] | null | undefined;
  of: "disk" | "pool";
}) {
  const intl = useIntl();
  const known = of === "disk" ? diskProblems : poolProblems;
  const list = (problems ?? []).filter((p) => known[p]);
  if (list.length === 0) {
    return null;
  }
  return (
    <ul className="flex list-disc flex-col gap-0.5 ps-5">
      {list.map((p) => (
        <li key={p}>{intl.formatMessage(known[p] as MessageDescriptor)}</li>
      ))}
    </ul>
  );
}

/** One fact of a list of them: a label and its value. */
export function Fact({ label, children }: { label: ReactNode; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-0.5">
      <dt className="text-muted-foreground text-xs">{label}</dt>
      <dd className="font-medium tabular-nums">{children}</dd>
    </div>
  );
}

/** A list of facts, laid out in columns. */
export function Facts({ children, label }: { children: ReactNode; label?: string }) {
  return (
    <dl
      className="grid grid-cols-2 gap-x-6 gap-y-3 sm:grid-cols-3 lg:grid-cols-4"
      {...(label ? { "aria-label": label } : {})}
    >
      {children}
    </dl>
  );
}

/** A section of a screen, with its heading. */
export function Section({
  title,
  description,
  actions,
  children,
  className,
}: {
  title: ReactNode;
  description?: ReactNode;
  actions?: ReactNode;
  children: ReactNode;
  className?: string;
}) {
  return (
    <section className={cn("flex flex-col gap-3", className)}>
      <div className="flex flex-wrap items-end justify-between gap-2">
        <div className="flex flex-col gap-0.5">
          <h2 className="font-semibold text-lg">{title}</h2>
          {description ? <p className="text-muted-foreground text-sm">{description}</p> : null}
        </div>
        {actions ? <div className="flex flex-wrap gap-2">{actions}</div> : null}
      </div>
      {children}
    </section>
  );
}
