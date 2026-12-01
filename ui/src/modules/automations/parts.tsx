import { Link } from "@tanstack/react-router";
import { ArrowLeft, Check, Copy } from "lucide-react";
import { type ComponentType, type ReactNode, useCallback, useId, useRef, useState } from "react";
import { type IntlShape, useIntl } from "react-intl";
import { isOn, useModuleStates } from "@/app/modules";
import { ScreenMessages, ScreenSkeleton } from "@/app/screens/catalog";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { type ChangeRequest, useChangeFlow } from "@/app/screens/changes/flow";
import { useKindLabels } from "@/app/screens/resources/labels";
import { ModuleOff } from "@/app/screens/resources/layout";
import { Button } from "@/design/components/ui/button";
import { Switch } from "@/design/components/ui/choice";
import { Alert, Badge } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Tooltip } from "@/design/components/ui/overlay";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { ErrorState } from "@/design/components/ui/states";
import { toast } from "@/design/components/ui/toaster";
import type { ChangeSet, ResourceChange } from "@/lib/changes";
import {
  type Place,
  type RunState,
  type StepRecord,
  type Trigger,
  usePlaceChoices,
  type Workflow,
} from "./api";
import { AutomationsMessages } from "./catalog";
import { m } from "./messages";

export { m };

type BadgeVariant = "neutral" | "success" | "warning" | "danger" | "info" | "outline";

/** The color each state of a run shows in; the word is always beside it. */
const runVariants: Record<RunState, BadgeVariant> = {
  queued: "neutral",
  running: "info",
  waiting: "warning",
  succeeded: "success",
  failed: "danger",
  canceled: "outline",
  rejected: "outline",
  skipped: "outline",
};

/** Where a run is, in a word and a color. */
export function RunStateBadge({ state, dryRun }: { state: string; dryRun?: boolean }) {
  const intl = useIntl();
  return (
    <span className="flex flex-wrap items-center gap-1">
      <Badge variant={runVariants[state as RunState] ?? "neutral"}>
        {intl.formatMessage(m("automations.run.state"), { state })}
      </Badge>
      {dryRun ? (
        <Badge variant="outline">{intl.formatMessage(m("automations.run.dryRun"))}</Badge>
      ) : null}
    </span>
  );
}

const stepVariants: Record<StepRecord["state"], BadgeVariant> = {
  pending: "neutral",
  running: "info",
  waiting: "warning",
  succeeded: "success",
  failed: "danger",
  skipped: "outline",
  canceled: "outline",
};

/** Where a step of a run is. */
export function StepStateBadge({ state }: { state: StepRecord["state"] }) {
  const intl = useIntl();
  return (
    <Badge variant={stepVariants[state] ?? "neutral"}>
      {intl.formatMessage(m("automations.step.state"), { state })}
    </Badge>
  );
}

/** Whether a workflow runs, in a word: paused, or as its status says. */
export function WorkflowStateBadge({ workflow }: { workflow: Workflow }) {
  const intl = useIntl();
  if (workflow.spec.disabled) {
    return <Badge variant="outline">{intl.formatMessage(m("automations.workflow.paused"))}</Badge>;
  }
  const phase = workflow.status?.phase ?? "pending";
  const variant: BadgeVariant =
    phase === "ready"
      ? "success"
      : phase === "failed"
        ? "danger"
        : phase === "degraded"
          ? "warning"
          : "neutral";
  return (
    <Badge variant={variant}>
      {intl.formatMessage(m("automations.workflow.phase"), { phase })}
    </Badge>
  );
}

/** A place's name: the server, a reseller or an account. */
export function placeName(intl: IntlShape, place: Place): string {
  return intl.formatMessage(m("automations.owner.place"), {
    level: place.scope.level,
    name: place.name,
  });
}

/**
 * Who something new belongs to: the server, a reseller or an account,
 * among the places the person may add workflows. Someone with one place
 * isn't asked.
 */
export function OwnerField({
  value,
  onChange,
}: {
  value: string;
  onChange: (place: string) => void;
}) {
  const intl = useIntl();
  const { places, pending, error, retry } = usePlaceChoices();
  if (error) {
    return (
      <ErrorState
        title={intl.formatMessage(m("automations.owner.failed"))}
        error={error}
        onRetry={retry}
      />
    );
  }
  if (pending) {
    return null;
  }
  if (places.length === 0) {
    return (
      <Alert tone="warning" title={intl.formatMessage(m("automations.owner.none"))}>
        {intl.formatMessage(m("automations.owner.noneHelp"))}
      </Alert>
    );
  }
  if (places.length === 1) {
    return null;
  }
  return (
    <Field
      label={intl.formatMessage(m("automations.owner.label"))}
      description={intl.formatMessage(m("automations.owner.help"))}
    >
      <Select value={value} onValueChange={onChange}>
        <SelectTrigger>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {places.map((p) => (
            <SelectItem key={p.key} value={p.key}>
              {placeName(intl, p)}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </Field>
  );
}

/**
 * The place new things belong to at first, the first one the person may
 * add workflows, and whether the places are still loading; empty when
 * there's none, or when enabled is false, for a workflow that has one.
 */
export function useDefaultOwner(enabled = true): { place: string; pending: boolean } {
  const { places, pending } = usePlaceChoices(enabled);
  return { place: places[0]?.key ?? "", pending };
}

/** What starts a workflow, in a few words. */
export function triggerText(intl: IntlShape, trigger: Trigger): string {
  switch (trigger.type) {
    case "schedule":
      return intl.formatMessage(m("automations.trigger.scheduleText"), {
        schedule: trigger.schedule ?? "",
        zone: trigger.timezone || "none",
      });
    case "event":
      return intl.formatMessage(m("automations.trigger.eventText"), {
        events: (trigger.events ?? []).join(", "),
      });
    case "webhook":
      return intl.formatMessage(m("automations.trigger.webhookText"));
    default:
      return intl.formatMessage(m("automations.trigger.manualText"));
  }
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
  if (!isOn(states, "automations")) {
    return <ModuleOff module="automations" />;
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

/** A label and its value, in a list of facts. */
export function Fact({ label, children }: { label: ReactNode; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-0.5">
      <dt className="text-muted-foreground text-xs">{label}</dt>
      <dd className="text-sm">{children}</dd>
    </div>
  );
}

/** A switch with its label beside it, and help under the label. */
export function SwitchRow({
  checked,
  onCheckedChange,
  label,
  description,
  className,
}: {
  checked: boolean;
  onCheckedChange: (checked: boolean) => void;
  label: ReactNode;
  description?: ReactNode;
  className?: string;
}) {
  const id = useId();
  return (
    <div className={`flex items-start gap-2 ${className ?? ""}`}>
      <Switch id={id} checked={checked} onCheckedChange={onCheckedChange} />
      <span className="flex flex-col gap-0.5">
        <Label htmlFor={id}>{label}</Label>
        {description ? <span className="text-muted-foreground text-xs">{description}</span> : null}
      </span>
    </div>
  );
}

/** A link back up, above a screen's title. */
export function BackLink({ to, children }: { to: string; children: ReactNode }) {
  return (
    <Link
      activeOptions={{ exact: true }}
      to={to}
      className="flex w-fit items-center gap-1 text-muted-foreground text-sm hover:text-foreground"
    >
      <ArrowLeft className="size-4 rtl:rotate-180" aria-hidden="true" />
      {children}
    </Link>
  );
}

/** Copies text, such as a webhook's address, and says so. */
export function CopyButton({ text, label }: { text: string; label: string }) {
  const intl = useIntl();
  const [copied, setCopied] = useState(false);
  const failed = () => toast.error(intl.formatMessage(m("automations.copyFailed")));
  const name = copied ? intl.formatMessage(m("automations.copied")) : label;
  return (
    <Tooltip content={name}>
      <Button
        variant="ghost"
        size="icon-sm"
        aria-label={name}
        onClick={() => {
          if (!navigator.clipboard) {
            failed();
            return;
          }
          navigator.clipboard.writeText(text).then(() => setCopied(true), failed);
        }}
      >
        {copied ? <Check aria-hidden="true" /> : <Copy aria-hidden="true" />}
      </Button>
    </Tooltip>
  );
}

/** What a change that removes data asks to have typed before it is applied. */
export interface ChangeConfirm {
  confirmText?: string;
}

/**
 * Takes a change the module builds through its preview and applying it,
 * in the panel's change dialog: start opens the dialog on the preview.
 * onRefused hears why a change couldn't be previewed, for a form to show
 * the fields at fault. With renderOutput, the dialog stays open once the
 * change is applied and shows what its actions returned when they finish,
 * which onApplied is too early to see.
 */
export function useChange(
  options: {
    onApplied?: (applied: ChangeSet) => void;
    onRefused?: (error: unknown) => void;
    renderOutput?: (change: ResourceChange) => ReactNode;
  } = {},
): {
  start: (
    title: string,
    description: string | undefined,
    request: ChangeRequest,
    confirm?: ChangeConfirm,
  ) => void;
  dialog: ReactNode;
} {
  const labels = useKindLabels();
  const flow = useChangeFlow({
    ...(options.onApplied ? { onApplied: options.onApplied } : {}),
    ...(options.renderOutput ? { keep: true } : {}),
  });
  const refused = useRef(options.onRefused);
  refused.current = options.onRefused;
  const [open, setOpen] = useState(false);
  const [what, setWhat] = useState<{
    title: string;
    description?: string;
    confirmText?: string;
  } | null>(null);
  const start = useCallback(
    (
      title: string,
      description: string | undefined,
      request: ChangeRequest,
      confirm: ChangeConfirm = {},
    ) => {
      setWhat({
        title,
        ...(description ? { description } : {}),
        ...(confirm.confirmText ? { confirmText: confirm.confirmText } : {}),
      });
      setOpen(true);
      // What kept the change from planning shows in the dialog.
      flow.preview(request).catch((error: unknown) => refused.current?.(error));
    },
    [flow],
  );
  const dialog = what ? (
    <ChangeDialog
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        if (!next) {
          setWhat(null);
        }
      }}
      title={what.title}
      {...(what.description ? { description: what.description } : {})}
      {...(what.confirmText ? { confirmText: what.confirmText } : {})}
      flow={flow}
      kindLabel={labels.kind}
      resourceName={labels.resourceName}
      {...(options.renderOutput ? { renderOutput: options.renderOutput } : {})}
    />
  ) : null;
  return { start, dialog };
}

/** Saves text as a file the browser downloads. */
export function download(filename: string, text: string, type = "application/yaml") {
  const url = URL.createObjectURL(new Blob([text], { type }));
  const a = document.createElement("a");
  a.href = url;
  a.download = filename;
  a.click();
  URL.revokeObjectURL(url);
}

/**
 * A screen with the panel's screen messages beside the module's, for the
 * change previews and forms the module's screens share with the panel's,
 * and with the module's own screens' words.
 */
export function withScreenMessages<P extends object>(Screen: ComponentType<P>): ComponentType<P> {
  return function WithScreenMessages(props: P) {
    return (
      <ScreenMessages>
        <AutomationsMessages>
          <Screen {...props} />
        </AutomationsMessages>
      </ScreenMessages>
    );
  };
}
