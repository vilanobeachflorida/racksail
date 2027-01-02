import { Link } from "@tanstack/react-router";
import { SquareTerminal } from "lucide-react";
import { useId, useState } from "react";
import { useIntl } from "react-intl";
import { keptTerminal, Terminal, ticketTransport } from "@/design/components/terminal";
import { Button } from "@/design/components/ui/button";
import { Alert, Progress } from "@/design/components/ui/display";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { type OwnTerminal, openTerminal, type TerminalStart } from "./api";
import { m } from "./ids";
import { keptAs, useTerminalUpdates } from "./own-terminal";

/**
 * The person's assistant terminal in the dock. Its program goes on while
 * the dock is closed or shows the chat, until the person ends it, signs
 * out or closes the page.
 */
export default function TerminalView({ own }: { own: OwnTerminal }) {
  const intl = useIntl();
  const api = useApi();
  const id = useId();
  const kept = keptAs(own.id);
  const [start, setStart] = useState<TerminalStart | null>(() =>
    keptTerminal(kept) ? "continue" : null,
  );
  useTerminalUpdates(own.ready ? undefined : own.id);
  const program = own.title;
  if (start) {
    return (
      <Terminal
        label={intl.formatMessage(m("ai.terminal.label"), { program })}
        keep={kept}
        onEnd={() => setStart(null)}
        connect={(before) =>
          ticketTransport(
            () => openTerminal(api, before > 0 ? "continue" : start),
            (error) => errorMessage(intl, error),
          )
        }
        copies
        shiftEnter={"\n"}
        focus
        className="min-h-0 flex-1 rounded-none border-0"
      />
    );
  }
  return (
    <div className="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto px-4 py-6">
      {own.ready ? (
        <>
          <div className="flex flex-col items-center gap-3 text-center">
            <SquareTerminal className="size-8 text-muted-foreground" aria-hidden="true" />
            <h3 className="font-semibold" translate="no">
              {program}
            </h3>
            <p className="max-w-md text-muted-foreground text-sm">
              {intl.formatMessage(m("ai.terminal.intro"))}
            </p>
            <div className="flex flex-wrap justify-center gap-2">
              <Button onClick={() => setStart("new")}>
                {intl.formatMessage(m("ai.terminal.start"))}
              </Button>
              <Button variant="outline" onClick={() => setStart("continue")}>
                {intl.formatMessage(m("ai.terminal.continue"))}
              </Button>
            </div>
          </div>
          <div className="mx-auto flex max-w-md flex-col gap-2 text-muted-foreground text-sm">
            <p>{intl.formatMessage(m("ai.terminal.signIn"))}</p>
            <p>{intl.formatMessage(m("ai.terminal.stays"))}</p>
          </div>
        </>
      ) : own.failed ? (
        <Alert
          tone="danger"
          title={intl.formatMessage(m("ai.terminal.failed"), { program })}
          actions={
            <Button asChild size="sm" variant="outline">
              <Link to="/ai/terminal">{intl.formatMessage(m("ai.terminal.seeWhy"))}</Link>
            </Button>
          }
        />
      ) : (
        <div role="status" className="mx-auto flex w-full max-w-md flex-col gap-3 py-6 text-center">
          <p id={id} className="font-medium">
            {intl.formatMessage(m("ai.terminal.installing"), { program })}
          </p>
          <Progress value={null} aria-labelledby={id} />
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("ai.terminal.installingHelp"))}
          </p>
        </div>
      )}
    </div>
  );
}
