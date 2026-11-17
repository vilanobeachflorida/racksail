import { Link } from "@tanstack/react-router";
import { Workflow } from "lucide-react";
import type { ReactNode } from "react";
import { useIntl } from "react-intl";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { StatusDot } from "@/design/components/ui/states";
import { useFormat } from "@/lib/format";
import { paths, useRuns } from "./api";
import { AutomationsMessages } from "./catalog";
import { m } from "./messages";

/** A day, in milliseconds: failures older than this are no news. */
const day = 24 * 60 * 60 * 1000;

const link = "text-primary text-sm underline-offset-4 hover:underline focus-visible:focus-ring";

/** The card's frame, with the module's name, which the shell's words hold. */
function Frame({ children, footer }: { children: ReactNode; footer?: ReactNode }) {
  const intl = useIntl();
  return (
    <Card aria-labelledby="automations-card" className="h-full">
      <CardHeader>
        <CardTitle id="automations-card" className="flex items-center gap-2">
          <Workflow className="size-4" aria-hidden="true" />
          <Link to={paths.workflows} className="hover:underline">
            {intl.formatMessage(m("automations.name"))}
          </Link>
        </CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-2 text-sm">{children}</CardContent>
      {footer ? <CardFooter>{footer}</CardFooter> : null}
    </Card>
  );
}

/** How automations go: runs that wait for someone, and those that failed lately. */
function Summary() {
  const intl = useIntl();
  const format = useFormat();
  const runs = useRuns({ limit: 100 });
  if (runs.isPending) {
    return <Skeleton className="h-12 w-full" />;
  }
  if (runs.isError) {
    return (
      <p className="text-muted-foreground">{intl.formatMessage(m("automations.card.failed"))}</p>
    );
  }
  const now = Date.now();
  const waiting = runs.data.filter(
    (r) => r.state === "waiting" && r.waiting?.reason === "approval",
  );
  const failed = runs.data.filter(
    (r) => r.state === "failed" && now - new Date(r.ended ?? r.queued).getTime() < day,
  );
  const last = runs.data[0];
  return (
    <>
      {waiting[0] ? (
        <Link to={paths.run(waiting[0].workflow, waiting[0].id)} className={link}>
          {intl.formatMessage(m("automations.card.waiting"), {
            count: waiting.length,
            name: waiting[0].workflowName,
          })}
        </Link>
      ) : null}
      {failed[0] ? (
        <Link to={paths.runs} className="rounded-sm hover:underline focus-visible:focus-ring">
          <StatusDot
            status="error"
            label={intl.formatMessage(m("automations.card.failedRuns"), { count: failed.length })}
          />
        </Link>
      ) : null}
      {waiting.length === 0 && failed.length === 0 ? (
        last ? (
          <StatusDot
            status="ok"
            label={intl.formatMessage(m("automations.card.quiet"), {
              name: last.workflowName,
              when: format.relative(new Date(last.queued)),
            })}
          />
        ) : (
          <p className="text-muted-foreground">{intl.formatMessage(m("automations.card.none"))}</p>
        )
      ) : null}
    </>
  );
}

export default function AutomationsCard() {
  return (
    <AutomationsMessages
      fallback={
        <Frame>
          <Skeleton className="h-12 w-full" />
        </Frame>
      }
    >
      <Frame footer={<OpenLink />}>
        <Summary />
      </Frame>
    </AutomationsMessages>
  );
}

function OpenLink() {
  const intl = useIntl();
  return (
    <Link to={paths.workflows} className={link}>
      {intl.formatMessage(m("automations.card.open"))}
    </Link>
  );
}
