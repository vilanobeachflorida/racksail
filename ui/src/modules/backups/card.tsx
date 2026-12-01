import { Link } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { useFormat } from "@/lib/format";
import { base, list, useHomeOwner, useOverview } from "./api";
import { BackupsMessages } from "./catalog";
import { m } from "./ids";
import { OutcomeDot } from "./parts";

/** How backups go, for the home screen: when the last one was, how it went, and the next. */
function Summary() {
  const intl = useIntl();
  const f = useFormat();
  const owner = useHomeOwner();
  const overview = useOverview(owner);
  if (overview.isPending) {
    return <Skeleton className="h-24 w-full" />;
  }
  if (overview.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("backups.card.failed"))}
        error={overview.error}
        onRetry={() => void overview.refetch()}
      />
    );
  }
  const ov = overview.data;
  const policies = list(ov.policies);
  const last = policies
    .map((p) => p.last)
    .filter((r) => r !== undefined && r !== null)
    .sort((a, b) => (b?.started ?? "").localeCompare(a?.started ?? ""))[0];
  const next = policies
    .filter((p) => p.next && !p.paused)
    .map((p) => new Date(p.next as string).getTime())
    .sort((a, b) => a - b)[0];
  if (policies.length === 0) {
    return (
      <div className="flex flex-col gap-2 text-sm">
        <p>
          {intl.formatMessage(
            owner.level === "account"
              ? m("backups.overview.notCovered")
              : m("backups.overview.noPolicies"),
          )}
        </p>
        <Link to={base} className="text-primary hover:underline focus-visible:focus-ring">
          {intl.formatMessage(m("backups.card.open"))}
        </Link>
      </div>
    );
  }
  return (
    <div className="flex flex-col gap-2 text-sm">
      <p>
        {ov.lastBackup
          ? intl.formatMessage(m("backups.card.last"), {
              when: f.relative(new Date(ov.lastBackup)),
            })
          : intl.formatMessage(m("backups.card.never"))}
      </p>
      {owner.level === "account" ? null : <OutcomeDot outcome={last?.outcome} />}
      {next ? (
        <p className="text-muted-foreground">
          {intl.formatMessage(m("backups.card.next"), { when: f.relative(next) })}
        </p>
      ) : null}
      <Link
        to={`${base}/restore`}
        className="text-primary hover:underline focus-visible:focus-ring"
      >
        {intl.formatMessage(m("backups.overview.restore"))}
      </Link>
    </div>
  );
}

/** The home screen shows a module's card as it is, so the card has its own frame and title. */
export default function BackupsCard() {
  const intl = useIntl();
  return (
    <Card aria-labelledby="backups-card" className="h-full">
      <CardHeader>
        <CardTitle id="backups-card">{intl.formatMessage(m("backups.name"))}</CardTitle>
      </CardHeader>
      <CardContent>
        <BackupsMessages optional fallback={<Skeleton className="h-24 w-full" />}>
          <Summary />
        </BackupsMessages>
      </CardContent>
    </Card>
  );
}
