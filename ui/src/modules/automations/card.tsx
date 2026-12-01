import { Link } from "@tanstack/react-router";
import { Workflow } from "lucide-react";
import type { ReactNode } from "react";
import { useIntl } from "react-intl";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState, StatusDot } from "@/design/components/ui/states";
import { useFormat } from "@/lib/format";
import { paths, useOverview } from "./api";
import { AutomationsMessages } from "./catalog";
import { m } from "./messages";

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

/**
 * How automations go: runs that wait for someone, and those that failed in
 * the last day, counted over every run, however busy the server is.
 */
function Summary() {
  const intl = useIntl();
  const format = useFormat();
  const overview = useOverview();
  if (overview.isPending) {
    return <Skeleton className="h-12 w-full" />;
  }
  if (overview.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("automations.card.failed"))}
        error={overview.error}
        onRetry={() => void overview.refetch()}
      />
    );
  }
  const { approvals, failed, last } = overview.data;
  const newest = overview.data.waiting?.[0];
  return (
    <>
      {approvals > 0 && newest ? (
        <Link to={paths.run(newest.workflow, newest.id)} className={link}>
          {intl.formatMessage(m("automations.card.waiting"), {
            count: approvals,
            name: newest.workflowName,
          })}
        </Link>
      ) : null}
      {failed > 0 ? (
        <Link to={paths.runs} className="rounded-sm hover:underline focus-visible:focus-ring">
          <StatusDot
            status="error"
            label={intl.formatMessage(m("automations.card.failedRuns"), { count: failed })}
          />
        </Link>
      ) : null}
      {approvals === 0 && failed === 0 ? (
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
