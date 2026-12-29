import { useNavigate, useSearch } from "@tanstack/react-router";
import { useEffect, useRef, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent } from "@/design/components/ui/card";
import { Alert } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { messages } from "../messages";
import { usePermission } from "../modules";
import { powerMessages as m } from "../screens/messages";
import { When } from "../screens/resources/values";
import { ChangeDialog, useChangeFlow } from "../settings/change-flow";
import { type Server, useServer } from "./api";
import { type PowerAction, powerCommands, powerPath } from "./commands";
import { ServerWaiting } from "./waiting";

const words = {
  restart: {
    help: m.powerRestartHelp,
    button: m.powerRestartButton,
    waiting: m.powerRestarting,
    waitingHelp: m.powerRestartingHelp,
    failed: m.powerNoRestart,
  },
  shut_down: {
    help: m.powerShutDownHelp,
    button: m.powerShutDownButton,
    waiting: m.powerStopping,
    waitingHelp: m.powerStoppingHelp,
    failed: m.powerStaysOn,
  },
};

/** The buttons that restart the server and turn it off, and what follows them. */
function Power({ server }: { server: Server }) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const navigate = useNavigate();
  const [stops, setStops] = useState<{ action: PowerAction; job?: string | undefined } | null>(
    null,
  );
  const asked = useRef<PowerAction>("restart");
  const flow = useChangeFlow({
    restarts: true,
    onApplied: (applied) => setStops({ action: asked.current, job: applied?.job || undefined }),
  });
  const ask = (action: PowerAction) => {
    asked.current = action;
    void flow.preview((dryRun) =>
      unwrap(
        api.POST(`/api/v1/core/server/{id}/actions/${action}`, {
          params: { path: { id: server.id }, query: { dryRun } },
        }),
      ),
    );
  };
  // The menus and the command bar ask for one of them by the address, which
  // forgets it at once, so that going back or reloading doesn't ask again.
  const search = useSearch({ strict: false }) as { action?: unknown };
  const offered = powerCommands.filter((c) => allowed(c.permission));
  const wanted = offered.find((c) => c.action === search.action)?.action;
  const latest = useRef(ask);
  latest.current = ask;
  useEffect(() => {
    if (wanted) {
      latest.current(wanted);
      void navigate({ to: powerPath, replace: true });
    }
  }, [wanted, navigate]);
  if (stops) {
    const says = words[stops.action];
    return (
      <ServerWaiting
        words={{
          title: intl.formatMessage(says.waiting),
          help: intl.formatMessage(says.waitingHelp),
          late: intl.formatMessage(m.powerLate),
          failed: intl.formatMessage(says.failed),
          ...(stops.action === "shut_down"
            ? {
                off: {
                  title: intl.formatMessage(m.powerOff),
                  help: intl.formatMessage(m.powerOffHelp),
                },
              }
            : {}),
        }}
        headingLevel={2}
        to="/"
        job={stops.job}
        onAgain={() => setStops(null)}
      />
    );
  }
  if (offered.length === 0) {
    return <Alert tone="info">{intl.formatMessage(m.powerReadOnly)}</Alert>;
  }
  return (
    <>
      <ul className="flex flex-col divide-y divide-border">
        {offered.map(({ action, label }) => (
          <li
            key={action}
            className="flex flex-col items-start gap-3 py-4 first:pt-0 last:pb-0 sm:flex-row sm:items-center sm:justify-between sm:gap-6"
          >
            <div className="flex min-w-0 flex-col gap-1">
              <h2 className="font-medium">{intl.formatMessage(label)}</h2>
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(words[action].help)}
              </p>
            </div>
            <Button
              variant={action === "restart" ? "outline" : "destructive"}
              disabled={flow.busy}
              aria-haspopup="dialog"
              onClick={() => ask(action)}
            >
              {intl.formatMessage(words[action].button)}
            </Button>
          </li>
        ))}
      </ul>
      <ChangeDialog flow={flow} />
    </>
  );
}

/** The settings page that restarts the server and turns it off. */
export default function PowerSettings() {
  const intl = useIntl();
  const server = useServer();
  const started = server.data?.status?.startedAt;
  return (
    <div className="mx-auto flex max-w-3xl flex-col gap-6">
      <div className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(messages.powerTitle)}</h1>
        {started ? (
          <p className="text-muted-foreground">
            {intl.formatMessage(m.powerStarted, { when: <When key="started" time={started} /> })}
          </p>
        ) : null}
      </div>
      {server.data ? (
        <Card>
          <CardContent>
            <Power server={server.data} />
          </CardContent>
        </Card>
      ) : server.isPending ? (
        <Skeleton className="h-48" aria-busy="true" />
      ) : server.isError ? (
        <ErrorState
          title={intl.formatMessage(m.powerFailed)}
          error={server.error}
          onRetry={() => void server.refetch()}
        />
      ) : (
        <Alert tone="info" title={intl.formatMessage(m.powerNone)} />
      )}
    </div>
  );
}
