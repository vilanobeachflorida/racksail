import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ArrowLeft } from "lucide-react";
import { type ReactNode, useCallback, useState } from "react";
import { type IntlShape, useIntl } from "react-intl";
import { isOn, useModuleStates, usePermission } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import { ScreenMessages, ScreenSkeleton } from "@/app/screens/catalog";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { useChangeFlow } from "@/app/screens/changes/flow";
import type { ChangeOptions } from "@/app/screens/resources/api";
import { useKindLabels } from "@/app/screens/resources/labels";
import { ModuleOff } from "@/app/screens/resources/layout";
import { resourcesKey } from "@/app/screens/resources/queries";
import { Alert } from "@/design/components/ui/display";
import { ErrorState, type Status } from "@/design/components/ui/states";
import type { ChangeSet } from "@/lib/changes";
import { createFormatters } from "@/lib/format";
import { cn } from "@/lib/utils";
import { kindNames, statusKey } from "./api";
import { AiMessages } from "./catalog";
import { m } from "./ids";

/** A screen of the module, with the panel's screens' words and the module's own. */
export function AiScreen({ children }: { children: ReactNode }) {
  return (
    <ScreenMessages>
      <AiMessages>{children}</AiMessages>
    </ScreenMessages>
  );
}

/** A screen's heading, what it is for, and what can be done from it; it names the page too. */
export function ScreenHeader({
  title,
  description,
  actions,
  back,
}: {
  title: string;
  description?: ReactNode;
  actions?: ReactNode;
  /** The screen to go back to, with its name. */
  back?: { to: string; label: string };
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
          <h1 className="font-semibold text-2xl">{title}</h1>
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
  if (!isOn(states, "ai")) {
    return <ModuleOff module="ai" />;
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

/**
 * Says the assistant has no model yet, as its status does while no
 * provider is on and no local model is set up: a state, not a failure.
 * The note says what waits for one; the links offer what the person may
 * set up.
 */
export function NoModel({ note }: { note?: ReactNode }) {
  const intl = useIntl();
  const allowed = usePermission();
  return (
    <Alert tone="warning" title={intl.formatMessage(m("ai.noModel.title"))}>
      {note ?? intl.formatMessage(m("ai.noModel"))}
      {allowed("ai.provider.create") ? (
        <>
          {" "}
          <Link to="/ai/providers" className="underline">
            {intl.formatMessage(m("ai.noModel.providers"))}
          </Link>
        </>
      ) : null}
      {allowed("ai.model.create") ? (
        <>
          {" "}
          <Link to="/ai/models" className="underline">
            {intl.formatMessage(m("ai.noModel.models"))}
          </Link>
        </>
      ) : null}
    </Alert>
  );
}

/** Sends a change: as a dry run for its preview, or applied. */
export type Sender = (options: ChangeOptions) => Promise<ChangeSet>;

/** What a change of the module's screens is. */
export interface AiChange {
  /** What the change is, such as "Download Qwen3 4B". */
  title: string;
  description?: string;
  send: Sender;
  /** Whether the change carries secret values, such as an API key, which are sent again to apply it. */
  carriesSecrets?: boolean;
  /** What has to be typed before the change applies, such as the name of what it deletes. */
  confirmText?: string;
  /** Follows the applied change in the dialog, as for a speed test whose result someone waits for. */
  keep?: boolean;
  onApplied?: (applied: ChangeSet) => void;
}

/**
 * Runs the module's changes through the panel's preview and applies them,
 * and loads what the screens show again once they are applied.
 */
export function useAiChange(): { launch: (change: AiChange) => void; dialog: ReactNode } {
  const labels = useKindLabels();
  const queryClient = useQueryClient();
  const [current, setCurrent] = useState<AiChange | null>(null);
  const [open, setOpen] = useState(false);
  const flow = useChangeFlow({
    keep: current?.keep ?? false,
    onApplied: (applied) => {
      for (const kind of Object.values(kindNames)) {
        void queryClient.invalidateQueries({ queryKey: resourcesKey(kind) });
      }
      void queryClient.invalidateQueries({ queryKey: statusKey });
      current?.onApplied?.(applied);
    },
  });
  const launch = useCallback(
    (change: AiChange) => {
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

/**
 * A count of bytes for people: "2.4 GB". Memory is counted in binary
 * units, "16 GiB", as everywhere else in the panel.
 */
export function formatBytes(
  intl: IntlShape,
  bytes: number,
  { binary = false }: { binary?: boolean } = {},
): string {
  const units = ["byte", "kilobyte", "megabyte", "gigabyte", "terabyte"] as const;
  let value = bytes;
  let unit = 0;
  while (value >= 1000 && unit < units.length - 1) {
    value /= 1000;
    unit++;
  }
  // Intl's short byte unit is the word ("0 byte"); the panel's sizes read "B".
  if (binary || unit === 0) {
    return createFormatters(intl).bytes(bytes, { binary });
  }
  return intl.formatNumber(value, {
    style: "unit",
    unit: units[unit],
    unitDisplay: "short",
    maximumFractionDigits: value >= 100 ? 0 : 1,
  });
}

/** A count of tokens for people: "12K". */
export function formatTokens(intl: IntlShape, tokens: number): string {
  return intl.formatNumber(tokens, { notation: "compact", maximumFractionDigits: 1 });
}

/** A resource's phase as a status dot shows it. */
export function phaseStatus(phase: string | undefined): Status {
  switch (phase) {
    case "ready":
      return "ok";
    case "degraded":
      return "warning";
    case "failed":
      return "error";
    case "pending":
    case "applying":
    case "deleting":
      return "pending";
    default:
      return "unknown";
  }
}
