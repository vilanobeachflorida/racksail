import { Link } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { Skeleton } from "@/design/components/ui/skeleton";
import { useFormat } from "@/lib/format";
import { base, list, useHomeOwner, useOverview } from "./api";
import { BackupsMessages } from "./catalog";
import { m } from "./ids";
import { OutcomeDot } from "./parts";

/** How backups go, for the home screen: when the last one was, how it went, and the next. */
function Card() {
  const intl = useIntl();
  const f = useFormat();
  const owner = useHomeOwner();
  const overview = useOverview(owner);
  if (overview.isPending) {
    return <Skeleton className="h-24 w-full" />;
  }
  if (overview.isError) {
    return (
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(m("backups.card.failed"))}
      </p>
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

export default function BackupsCard() {
  return (
    <BackupsMessages optional fallback={<Skeleton className="h-24 w-full" />}>
      <Card />
    </BackupsMessages>
  );
}
