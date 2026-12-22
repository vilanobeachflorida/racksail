import { Link } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { phaseOf, useKinds } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState, StatusDot } from "@/design/components/ui/states";
import { ContainersMessages } from "./i18n";
import { messages as m } from "./messages";
import { type AppStatus, appKind, type StackStatus, stackKind, stoppingContainer } from "./model";

/**
 * The home screen's card: how many apps run, which need a look, and the
 * updates waiting. Its words load with it, apart from the shell's.
 */
export default function AppsCard() {
  const intl = useIntl();
  return (
    <ContainersMessages
      catalog="card"
      fallback={
        <Card aria-busy className="h-full">
          <CardHeader>
            <CardTitle>{intl.formatMessage(m.cardTitle)}</CardTitle>
          </CardHeader>
          <CardContent>
            <Skeleton className="h-5 w-2/3" />
          </CardContent>
        </Card>
      }
    >
      <Summary />
    </ContainersMessages>
  );
}

function Summary() {
  const intl = useIntl();
  const kinds = useKinds();
  const app = kinds.data?.find((k) => k.name === appKind);
  const stack = kinds.data?.find((k) => k.name === stackKind);
  const apps = useResourceList(app);
  const stacks = useResourceList(stack);
  const pending = kinds.isPending || apps.isPending;
  const items = apps.data?.items ?? [];
  const stackItems = stacks.data?.items ?? [];
  // A container that keeps stopping runs only for moments at a time.
  const running = items.filter((r) => {
    const status = r.status as AppStatus | null;
    return status?.container?.state === "running" && !stoppingContainer(status);
  }).length;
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
    <Card aria-labelledby="containers-card-title" aria-busy={pending} className="h-full">
      <CardHeader>
        <CardTitle id="containers-card-title">{intl.formatMessage(m.cardTitle)}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {pending ? (
          <>
            <Skeleton className="h-5 w-2/3" />
            <Skeleton className="h-5 w-1/2" />
          </>
        ) : apps.isError ? (
          <ErrorState
            title={intl.formatMessage(m.cardFailed)}
            error={apps.error}
            onRetry={() => void apps.refetch()}
          />
        ) : items.length === 0 && stackItems.length === 0 ? (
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
      </CardContent>
      <CardFooter>
        <Button asChild variant="outline" size="sm">
          <Link to="/containers">{intl.formatMessage(m.cardOpen)}</Link>
        </Button>
      </CardFooter>
    </Card>
  );
}
