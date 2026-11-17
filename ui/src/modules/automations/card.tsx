import { Link } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { Skeleton } from "@/design/components/ui/skeleton";
import { useFormat } from "@/lib/format";
import { paths, useRuns } from "./api";
import { AutomationsMessages } from "./catalog";
import { m } from "./messages";

/** A day, in milliseconds: failures older than this are no news. */
const day = 24 * 60 * 60 * 1000;

/** How automations go, for the home screen: runs that wait for someone, and those that failed lately. */
function Card() {
  const intl = useIntl();
  const format = useFormat();
  const runs = useRuns({ limit: 100 });
  if (runs.isPending) {
    return <Skeleton className="h-24 w-full" />;
  }
  if (runs.isError) {
    return (
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(m("automations.card.failed"))}
      </p>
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
  const link = "text-primary hover:underline focus-visible:focus-ring";
  return (
    <div className="flex flex-col gap-2 text-sm">
      {waiting[0] ? (
        <Link to={paths.run(waiting[0].workflow, waiting[0].id)} className={link}>
          {intl.formatMessage(m("automations.card.waiting"), {
            count: waiting.length,
            name: waiting[0].workflowName,
          })}
        </Link>
      ) : null}
      {failed[0] ? (
        <Link to={paths.runs} className="text-danger hover:underline focus-visible:focus-ring">
          {intl.formatMessage(m("automations.card.failedRuns"), { count: failed.length })}
        </Link>
      ) : null}
      {waiting.length === 0 && failed.length === 0 ? (
        <p>
          {last
            ? intl.formatMessage(m("automations.card.quiet"), {
                name: last.workflowName,
                when: format.relative(new Date(last.queued)),
              })
            : intl.formatMessage(m("automations.card.none"))}
        </p>
      ) : null}
      <Link to={paths.workflows} className={link}>
        {intl.formatMessage(m("automations.card.open"))}
      </Link>
    </div>
  );
}

export default function AutomationsCard() {
  return (
    <AutomationsMessages fallback={<Skeleton className="h-24 w-full" />}>
      <Card />
    </AutomationsMessages>
  );
}
