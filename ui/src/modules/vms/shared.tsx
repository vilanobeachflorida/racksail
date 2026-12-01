import type { ReactNode } from "react";
import { useCallback } from "react";
import type { MessageDescriptor } from "react-intl";
import { useIntl } from "react-intl";
import { isOn, useModuleStates, usePermission } from "@/app/modules";
import { ScreenMessages, ScreenSkeleton } from "@/app/screens/catalog";
import { useResourceChanges } from "@/app/screens/resources/actions";
import type { Kind, Resource } from "@/app/screens/resources/kinds";
import { ModuleOff } from "@/app/screens/resources/layout";
import { Badge } from "@/design/components/ui/display";
import { ErrorState, type Status, StatusDot } from "@/design/components/ui/states";
import type { ChangeSet } from "@/lib/changes";
import type { Machine } from "./api";
import { machineKind, useVmsKinds } from "./api";
import { VmsMessages } from "./i18n";
import { m } from "./m";

/** What a machine is doing, as a dot and its name: what Incus says, or what the panel is doing to it. */
export function machineState(machine: Machine): { status: Status; label: MessageDescriptor } {
  const st = machine.status;
  const phase = st?.phase;
  if (machine.deletedAt) {
    return { status: "off", label: m("vms.state.deleting") };
  }
  if ((st?.conditions ?? []).some((c) => c.reason === "WaitingForNetwork")) {
    return { status: "pending", label: m("vms.state.waiting") };
  }
  if (phase === "pending" || phase === "applying") {
    return { status: "pending", label: m("vms.state.applying") };
  }
  switch (st?.state) {
    case "running":
      return { status: "ok", label: m("vms.state.running") };
    case "stopped":
      return { status: "off", label: m("vms.state.stopped") };
    case "paused":
      return { status: "warning", label: m("vms.state.paused") };
    case "error":
      return { status: "error", label: m("vms.state.error") };
    case "missing":
      return { status: "error", label: m("vms.state.missing") };
  }
  return phase === "failed"
    ? { status: "error", label: m("vms.state.failed") }
    : { status: "unknown", label: m("vms.state.unknown") };
}

/** A machine's state, as a dot with its name. */
export function MachineState({ machine, hideLabel }: { machine: Machine; hideLabel?: boolean }) {
  const intl = useIntl();
  const { status, label } = machineState(machine);
  return (
    <StatusDot
      status={status}
      label={intl.formatMessage(label)}
      {...(hideLabel ? { hideLabel } : {})}
    />
  );
}

/** Whether a machine is a virtual machine or a system container. */
export function TypeBadge({ type }: { type: string }) {
  const intl = useIntl();
  return (
    <Badge variant="outline">
      {intl.formatMessage(type === "container" ? m("vms.type.container") : m("vms.type.vm"))}
    </Badge>
  );
}

/** The power actions a machine offers as it is now, the one to reach for first. */
export function powerActions(machine: Machine): string[] {
  if (machine.deletedAt) {
    return [];
  }
  switch (machine.status?.state) {
    case "running":
      return ["stop", "restart", ...(machine.spec.type === "vm" ? ["pause"] : [])];
    case "paused":
      return ["resume", "stop"];
    case "stopped":
      return ["start"];
  }
  return machine.spec.state === "running" ? ["stop"] : ["start"];
}

/** Whether the person may run one of a machine's actions, or another operation on machines. */
export function useMay(kind = machineKind): (operation: string) => boolean {
  const allowed = usePermission();
  return useCallback((operation: string) => allowed(`${kind}.${operation}`), [allowed, kind]);
}

/**
 * Runs one of a kind's actions, or a delete, on resources through the
 * change preview: the action's input first when it takes one.
 */
export function useKindActions() {
  const { launch, dialog } = useResourceChanges();
  const run = useCallback(
    (
      kind: Kind,
      resources: Resource[],
      action?: string,
      onApplied?: (applied: ChangeSet) => void,
    ) => {
      const found = action ? kind.actions?.find((a) => a.name === action) : undefined;
      if (action && !found) {
        return;
      }
      launch({
        kind,
        resources,
        ...(found ? { action: found } : {}),
        ...(onApplied ? { onApplied } : {}),
      });
    },
    [launch],
  );
  return { run, dialog };
}

export type RunAction = ReturnType<typeof useKindActions>["run"];

type Kinds = ReturnType<typeof useVmsKinds> & { machine: Kind; iso: Kind };

/**
 * Shows a screen of the module, with the panel's screens' words and its
 * own, once the panel has described its kinds, and what to do instead
 * while the module is off.
 */
export function VmsScreen({ children }: { children: (kinds: Kinds) => ReactNode }) {
  return (
    <ScreenMessages>
      <VmsMessages>
        <WithKinds>{children}</WithKinds>
      </VmsMessages>
    </ScreenMessages>
  );
}

function WithKinds({ children }: { children: (kinds: Kinds) => ReactNode }) {
  const intl = useIntl();
  const states = useModuleStates();
  const kinds = useVmsKinds();
  if (!isOn(states, "vms")) {
    return <ModuleOff module="vms" />;
  }
  if (kinds.pending) {
    return <ScreenSkeleton />;
  }
  const { machine, iso } = kinds;
  if (!machine || !iso) {
    return (
      <ErrorState
        title={intl.formatMessage(m("vms.kindsFailed"))}
        headingLevel={1}
        onRetry={kinds.refetch}
        {...(kinds.error ? { error: kinds.error } : {})}
      />
    );
  }
  return <>{children({ ...kinds, machine, iso })}</>;
}
