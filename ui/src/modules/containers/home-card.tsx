import { Link } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { phaseOf, useKinds } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { Skeleton } from "@/design/components/ui/skeleton";
import { StatusDot } from "@/design/components/ui/states";
import { messages as m } from "./messages";
import { type AppStatus, appKind, type StackStatus, stackKind } from "./model";

/** The home screen's card: how many apps run, which need a look, and the updates waiting. */
export default function AppsCard() {
  const intl = useIntl();
  const kinds = useKinds();
  const app = kinds.data?.find((k) => k.name === appKind);
  const stack = kinds.data?.find((k) => k.name === stackKind);
  const apps = useResourceList(app);
  const stacks = useResourceList(stack);
  if (kinds.isPending || apps.isPending) {
    return <Skeleton className="h-16 w-full" />;
  }
  const items = apps.data?.items ?? [];
  const stackItems = stacks.data?.items ?? [];
  const running = items.filter(
    (r) => (r.status as AppStatus | null)?.container?.state === "running",
  ).length;
  const failing = [...items, ...stackItems].filter((r) => {
    const phase = phaseOf(r);
    return phase === "failed" || phase === "degraded";
  }).length;
  const updates =
    items.filter((r) => (r.status as AppStatus | null)?.update?.available).length +
    stackItems.filter((r) =>
      ((r.status as StackStatus | null)?.services ?? []).some((s) => s.update?.available),
    ).length;
  return (
    <div className="flex flex-col gap-3">
      {items.length === 0 && stackItems.length === 0 ? (
        <p className="text-muted-foreground text-sm">{intl.formatMessage(m.cardEmpty)}</p>
      ) : (
        <ul className="flex flex-col gap-1.5 text-sm">
          <li>
            <StatusDot
              status={running === items.length ? "ok" : "warning"}
              label={intl.formatMessage(m.cardSummary, { running, count: items.length })}
            />
          </li>
          {stackItems.length > 0 ? (
            <li className="text-muted-foreground">
              {intl.formatMessage(m.cardStacks, { count: stackItems.length })}
            </li>
          ) : null}
          {failing > 0 ? (
            <li>
              <StatusDot
                status="error"
                label={intl.formatMessage(m.cardFailing, { count: failing })}
              />
            </li>
          ) : null}
          {updates > 0 ? (
            <li>
              <StatusDot
                status="pending"
                label={intl.formatMessage(m.cardUpdates, { count: updates })}
              />
            </li>
          ) : null}
        </ul>
      )}
      <Button asChild variant="outline" size="sm" className="self-start">
        <Link to="/containers">{intl.formatMessage(m.cardOpen)}</Link>
      </Button>
    </div>
  );
}
