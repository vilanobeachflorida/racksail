import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ArrowLeft } from "lucide-react";
import { type ReactNode, useCallback, useState } from "react";
import { type IntlShape, type MessageDescriptor, useIntl } from "react-intl";
import { isOn, useModuleStates } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import { ScreenMessages, ScreenSkeleton } from "@/app/screens/catalog";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { useChangeFlow } from "@/app/screens/changes/flow";
import type { ChangeOptions } from "@/app/screens/resources/api";
import { useKindLabels } from "@/app/screens/resources/labels";
import { ModuleOff } from "@/app/screens/resources/layout";
import { resourcesKey } from "@/app/screens/resources/queries";
import { Badge } from "@/design/components/ui/display";
import { ErrorState, type Status, StatusDot } from "@/design/components/ui/states";
import type { ChangeSet } from "@/lib/changes";
import { cn } from "@/lib/utils";
import {
  type DestinationType,
  type Frequency,
  kindNames,
  type Outcome,
  type PointSource,
  type Retention,
  type TestSummary,
} from "./api";
import { BackupsMessages } from "./catalog";
import { m } from "./ids";

/** A screen of the module, with the panel's screens' words and the module's own. */
export function BackupsScreen({ children }: { children: ReactNode }) {
  return (
    <ScreenMessages>
      <BackupsMessages>{children}</BackupsMessages>
    </ScreenMessages>
  );
}

/** A screen's heading, what it is for, and what can be done from it; it names the page too. */
export function ScreenHeader({
  title,
  description,
  actions,
  back,
  badges,
}: {
  title: string;
  description?: ReactNode;
  actions?: ReactNode;
  /** The screen to go back to, with its name. */
  back?: { to: string; label: string };
  badges?: ReactNode;
}) {
  usePageTitle(title);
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
  if (!isOn(states, "backups")) {
    return <ModuleOff module="backups" />;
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

/** One fact of a list of them: a label and its value. */
export function Fact({ label, children }: { label: ReactNode; children: ReactNode }) {
  return (
    <div className="flex min-w-0 flex-col gap-0.5">
      <dt className="text-muted-foreground text-xs">{label}</dt>
      <dd className="break-words font-medium tabular-nums">{children}</dd>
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

export const frequencyMessages: Record<Frequency, MessageDescriptor> = {
  hourly: m("backups.frequency.hourly"),
  daily: m("backups.frequency.daily"),
  weekly: m("backups.frequency.weekly"),
};

export const typeMessages: Record<DestinationType, MessageDescriptor> = {
  local: m("backups.type.local"),
  s3: m("backups.type.s3"),
  sftp: m("backups.type.sftp"),
  rest: m("backups.type.rest"),
  b2: m("backups.type.b2"),
  provider: m("backups.type.provider"),
};

export const sourceMessages: Record<PointSource, MessageDescriptor> = {
  backup: m("backups.source.backup"),
  snapshot: m("backups.source.snapshot"),
  request: m("backups.source.request"),
  change: m("backups.source.change"),
};

const outcomeMessages: Record<Outcome, MessageDescriptor> = {
  running: m("backups.outcome.running"),
  succeeded: m("backups.outcome.succeeded"),
  partial: m("backups.outcome.partial"),
  failed: m("backups.outcome.failed"),
  held: m("backups.outcome.held"),
};

const outcomeStatus: Record<Outcome, Status> = {
  running: "pending",
  succeeded: "ok",
  partial: "warning",
  failed: "error",
  held: "off",
};

/** How a backup went, as a dot with its word. */
export function OutcomeDot({ outcome }: { outcome: Outcome | undefined }) {
  const intl = useIntl();
  if (!outcome) {
    return <StatusDot status="unknown" label={intl.formatMessage(m("backups.outcome.none"))} />;
  }
  return (
    <StatusDot
      status={outcomeStatus[outcome]}
      label={intl.formatMessage(outcomeMessages[outcome])}
    />
  );
}

/** How a check or restore test went, as a dot with its word. */
export function TestDot({ test }: { test: TestSummary | undefined | null }) {
  const intl = useIntl();
  if (!test) {
    return <StatusDot status="unknown" label={intl.formatMessage(m("backups.test.none"))} />;
  }
  return (
    <StatusDot
      status={test.passed ? "ok" : "error"}
      label={intl.formatMessage(test.passed ? m("backups.test.passed") : m("backups.test.failed"))}
    />
  );
}

export function SourceBadge({ source }: { source: PointSource }) {
  const intl = useIntl();
  return <Badge variant="outline">{intl.formatMessage(sourceMessages[source])}</Badge>;
}

/** How many backups a retention keeps, in words: "7 daily, 4 weekly". */
export function retentionText(intl: IntlShape, keep: Retention | undefined): string {
  const parts: string[] = [];
  const add = (n: number | undefined, id: MessageDescriptor) => {
    if (n && n > 0) {
      parts.push(intl.formatMessage(id, { count: n }));
    }
  };
  add(keep?.last, m("backups.keep.last"));
  add(keep?.hourly, m("backups.keep.hourly"));
  add(keep?.daily, m("backups.keep.daily"));
  add(keep?.weekly, m("backups.keep.weekly"));
  add(keep?.monthly, m("backups.keep.monthly"));
  add(keep?.yearly, m("backups.keep.yearly"));
  return parts.length > 0
    ? intl.formatList(parts, { type: "unit" })
    : intl.formatMessage(m("backups.keep.newest"));
}

/** Sends a change: as a dry run for its preview, or applied. */
export type Sender = (options: ChangeOptions) => Promise<ChangeSet>;

/** What a change of the module's screens is. */
export interface BackupsChange {
  /** What the change is, such as "Back up nightly now". */
  title: string;
  description?: string;
  send: Sender;
  /** Whether the change carries secret values, which are sent again to apply it. */
  carriesSecrets?: boolean;
  /** What has to be typed before the change applies, such as the name of what it deletes. */
  confirmText?: string;
  /** Follows the applied change in the dialog, as for actions that answer when done. */
  keep?: boolean;
  onApplied?: (applied: ChangeSet) => void;
}

/**
 * Runs the module's changes through the panel's preview and applies them,
 * and loads what the screens show again once they are applied.
 */
export function useBackupsChange(): { launch: (change: BackupsChange) => void; dialog: ReactNode } {
  const labels = useKindLabels();
  const queryClient = useQueryClient();
  const [current, setCurrent] = useState<BackupsChange | null>(null);
  const [open, setOpen] = useState(false);
  const flow = useChangeFlow({
    keep: current?.keep ?? false,
    onApplied: (applied) => {
      for (const kind of Object.values(kindNames)) {
        void queryClient.invalidateQueries({ queryKey: resourcesKey(kind) });
      }
      void queryClient.invalidateQueries({ queryKey: ["backups"] });
      current?.onApplied?.(applied);
    },
  });
  const launch = useCallback(
    (change: BackupsChange) => {
      setCurrent(change);
      setOpen(true);
      // What kept the change from planning shows in the dialog.
      flow
        .preview({ send: change.send, ...(change.carriesSecrets ? { carriesSecrets: true } : {}) })
        .catch(() => {});
    },
    [flow],
  );
  if (!current) {
    return { launch, dialog: null };
  }
  const dialog = (
    <ChangeDialog
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        if (!next) {
          setCurrent(null);
        }
      }}
      title={current.title}
      {...(current.description ? { description: current.description } : {})}
      flow={flow}
      kindLabel={labels.kind}
      resourceName={labels.resourceName}
      {...(current.confirmText ? { confirmText: current.confirmText } : {})}
    />
  );
  return { launch, dialog };
}

/** A path, shown so it breaks where it has to rather than overflows. */
export function PathText({ path, className }: { path: string; className?: string }) {
  return (
    <span translate="no" className={cn("break-all font-mono text-sm", className)}>
      {path}
    </span>
  );
}
