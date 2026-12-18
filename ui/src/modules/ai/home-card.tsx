import { Link } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState, StatusDot } from "@/design/components/ui/states";
import { messageIds } from "@/lib/messages";
import { useStatus } from "./api";
import { AiMessages } from "./catalog";
import { DownloadBar } from "./download";
import { m } from "./ids";
import type entry from "./messages/en.json";

const title = messageIds<typeof entry>()("ai.name");

/**
 * The home screen's card: the model the assistant answers with, and the
 * tokens used this month against the budget. Its words load with it.
 */
export default function AssistantCard() {
  const intl = useIntl();
  const fallback = (
    <Card aria-busy className="h-full">
      <CardHeader>
        <CardTitle>{intl.formatMessage(title)}</CardTitle>
      </CardHeader>
      <CardContent>
        <Skeleton className="h-5 w-2/3" />
      </CardContent>
    </Card>
  );
  return (
    <AiMessages fallback={fallback}>
      <Summary />
    </AiMessages>
  );
}

function Summary() {
  const intl = useIntl();
  const status = useStatus();
  const preparing = status.data?.preparing;
  // A local model still downloading doesn't answer yet, nor one whose
  // service is down.
  const model = status.data?.models?.find((c) => !(preparing && c.local));
  const down = model?.local === true && status.data?.localDown === true;
  const budget = status.data?.budget;
  const used = status.data?.usedTokens ?? 0;
  return (
    <Card className="h-full">
      <CardHeader>
        <CardTitle>{intl.formatMessage(title)}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-2 text-sm">
        {status.isPending ? <Skeleton className="h-5 w-2/3" /> : null}
        {status.error ? (
          <ErrorState
            title={intl.formatMessage(m("ai.card.error"))}
            error={status.error}
            onRetry={() => void status.refetch()}
            headingLevel={3}
          />
        ) : null}
        {status.data ? (
          <>
            {!model && preparing ? (
              <>
                <StatusDot
                  status={preparing.failed ? "error" : "pending"}
                  label={intl.formatMessage(
                    m(preparing.failed ? "ai.card.preparingFailed" : "ai.card.preparing"),
                    { model: preparing.title },
                  )}
                />
                {preparing.failed ? null : (
                  <DownloadBar id={preparing.id} title={preparing.title} />
                )}
              </>
            ) : (
              <StatusDot
                status={down ? "error" : model ? "ok" : "warning"}
                label={
                  model
                    ? intl.formatMessage(
                        m(
                          down
                            ? "ai.card.localDown"
                            : model.local
                              ? "ai.card.local"
                              : "ai.card.model",
                        ),
                        { model: model.model },
                      )
                    : intl.formatMessage(m("ai.card.noModel"))
                }
              />
            )}
            <p className="text-muted-foreground">
              {budget == null
                ? intl.formatMessage(m("ai.card.tokens"), { used: intl.formatNumber(used) })
                : intl.formatMessage(m("ai.card.budget"), {
                    used: intl.formatNumber(used),
                    budget: intl.formatNumber(budget),
                  })}
            </p>
          </>
        ) : null}
      </CardContent>
      <CardFooter>
        <Button asChild size="sm" variant="outline">
          <Link to="/ai">{intl.formatMessage(m("ai.card.open"))}</Link>
        </Button>
      </CardFooter>
    </Card>
  );
}
