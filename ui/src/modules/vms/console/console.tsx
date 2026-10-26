import { Lock, Monitor, Play, SquareTerminal } from "lucide-react";
import { lazy, Suspense, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import type { Kind } from "@/app/screens/resources/kinds";
import { Terminal, webSocketTransport } from "@/design/components/terminal";
import { Button } from "@/design/components/ui/button";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState } from "@/design/components/ui/states";
import { consolePath, type Machine } from "../api";
import { m } from "../m";
import type { RunAction } from "../shared";

// The SPICE client loads the first time someone looks at a screen.
const SpiceScreen = lazy(() => import("./screen"));

/** The permission a machine's console takes. */
export const consolePermission = "vms.machine.console";

/**
 * A machine's console: a virtual machine's screen, or the serial console
 * of a virtual machine or a system container, in the browser.
 */
export function ConsoleTab({
  kind,
  machine,
  run,
}: {
  kind: Kind;
  machine: Machine;
  run: RunAction;
}) {
  const intl = useIntl();
  const allowed = usePermission();
  const vm = machine.spec.type === "vm";
  const [shown, setShown] = useState<"vga" | "serial">(vm ? "vga" : "serial");
  const name = machine.spec.name;
  const state = machine.status?.state;
  if (!allowed(consolePermission)) {
    return (
      <EmptyState
        icon={Lock}
        title={intl.formatMessage(m("vms.console.denied"))}
        description={intl.formatMessage(m("vms.console.deniedHelp"))}
      />
    );
  }
  if (state !== "running") {
    const resume = state === "paused";
    const action = resume ? "resume" : "start";
    return (
      <EmptyState
        icon={SquareTerminal}
        title={intl.formatMessage(m("vms.console.notRunning"), { name })}
        description={intl.formatMessage(m("vms.console.notRunningHelp"))}
        action={
          (state === "stopped" || resume) && allowed(`${kind.name}.${action}`) ? (
            <Button onClick={() => run(kind, [machine], action)}>
              <Play aria-hidden="true" />
              {intl.formatMessage(resume ? m("vms.power.resume") : m("vms.power.start"))}
            </Button>
          ) : undefined
        }
      />
    );
  }
  return (
    <div className="flex flex-col gap-4">
      {vm ? (
        <fieldset className="flex gap-2">
          <legend className="sr-only">{intl.formatMessage(m("vms.console.which"))}</legend>
          <Button
            variant={shown === "vga" ? "secondary" : "ghost"}
            size="sm"
            aria-pressed={shown === "vga"}
            onClick={() => setShown("vga")}
          >
            <Monitor aria-hidden="true" />
            {intl.formatMessage(m("vms.console.screen"))}
          </Button>
          <Button
            variant={shown === "serial" ? "secondary" : "ghost"}
            size="sm"
            aria-pressed={shown === "serial"}
            onClick={() => setShown("serial")}
          >
            <SquareTerminal aria-hidden="true" />
            {intl.formatMessage(m("vms.console.serial"))}
          </Button>
        </fieldset>
      ) : null}
      {shown === "vga" && vm ? (
        <Suspense fallback={<Skeleton className="h-96 w-full" />}>
          <SpiceScreen
            key={machine.id}
            path={consolePath(machine.id, "vga")}
            label={intl.formatMessage(m("vms.console.screenLabel"), { name })}
          />
        </Suspense>
      ) : (
        <Terminal
          key={machine.id}
          label={intl.formatMessage(m("vms.console.serialLabel"), { name })}
          connect={() => webSocketTransport(consolePath(machine.id, "serial"))}
          className="h-[28rem] w-full"
        />
      )}
      <p className="text-muted-foreground text-xs">
        {intl.formatMessage(m("vms.console.audited"))}
      </p>
    </div>
  );
}
