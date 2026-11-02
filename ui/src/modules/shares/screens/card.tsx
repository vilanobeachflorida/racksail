import { Link } from "@tanstack/react-router";
import { FolderTree } from "lucide-react";
import { useIntl } from "react-intl";
import { Skeleton } from "@/design/components/ui/skeleton";
import { useFormat } from "@/lib/format";
import { paths, useShares } from "../api";
import { m } from "../messages";
import { ShareState } from "../parts";

/** The shares at a glance, with those that need someone first. */
export default function SharesCard() {
  const intl = useIntl();
  const format = useFormat();
  const { shares, isPending } = useShares();
  if (isPending) {
    return <Skeleton className="h-24 w-full" />;
  }
  if (shares.length === 0) {
    return (
      <div className="flex flex-col items-start gap-2 text-sm">
        <p className="text-muted-foreground">{intl.formatMessage(m("shares.card.empty"))}</p>
        <Link to={paths.newShare} className="text-primary hover:underline">
          {intl.formatMessage(m("shares.card.add"))}
        </Link>
      </div>
    );
  }
  const trouble = shares.filter(
    (s) =>
      s.status?.phase === "failed" ||
      s.status?.phase === "degraded" ||
      s.status?.quotaWarned ||
      Boolean(s.status?.snapshotError),
  );
  const shown = [...trouble, ...shares.filter((s) => !trouble.includes(s))].slice(0, 4);
  const used = shares.reduce((sum, s) => sum + (s.status?.usedBytes ?? 0), 0);
  return (
    <div className="flex flex-col gap-3">
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(m("shares.card.summary"), {
          shares: shares.length,
          used: format.bytes(used, { binary: true }),
          trouble: trouble.length,
        })}
      </p>
      <ul className="flex flex-col gap-1">
        {shown.map((s) => (
          <li key={s.id}>
            <Link
              to={paths.share(s.id)}
              className="flex items-center justify-between gap-2 rounded-md px-2 py-1 hover:bg-accent"
            >
              <span className="flex min-w-0 items-center gap-2">
                <FolderTree className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
                <span className="truncate text-sm">{s.spec.name}</span>
              </span>
              <ShareState share={s} hideLabel />
            </Link>
          </li>
        ))}
      </ul>
      <Link to={paths.shares} className="text-primary text-sm hover:underline">
        {intl.formatMessage(m("shares.card.all"))}
      </Link>
    </div>
  );
}
