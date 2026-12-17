import { Link } from "@tanstack/react-router";
import { ChevronRight, FolderTree, Plus, Search, Users } from "lucide-react";
import { useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { Badge, Progress } from "@/design/components/ui/display";
import { Input } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { useFormat } from "@/lib/format";
import { kindNames, paths, quotaShare, type Share, useShares } from "../api";
import { m, ProtocolBadges, ShareState, withScreenMessages } from "../parts";

/** A share at a glance: what it holds, how it is reached and how full it is. */
export function ShareRow({ share }: { share: Share }) {
  const intl = useIntl();
  const format = useFormat();
  const used = share.status?.usedBytes ?? 0;
  const quota = share.spec.quotaBytes ?? 0;
  const full = quotaShare(share);
  return (
    <li>
      <Link
        to={paths.share(share.id)}
        className="flex items-center gap-4 rounded-lg border border-border bg-card p-4 hover:bg-accent focus-visible:focus-ring"
      >
        <span className="flex min-w-0 flex-1 flex-col gap-1">
          <span className="flex flex-wrap items-center gap-2">
            <span className="truncate font-medium">{share.spec.name}</span>
            {share.spec.timeMachine?.enabled ? (
              <Badge variant="info">{intl.formatMessage(m("shares.list.timeMachine"))}</Badge>
            ) : null}
            {share.spec.readOnly ? (
              <Badge variant="outline">{intl.formatMessage(m("shares.list.readOnly"))}</Badge>
            ) : null}
            {share.status?.suspended ? (
              <Badge variant="warning">{intl.formatMessage(m("shares.list.suspended"))}</Badge>
            ) : null}
          </span>
          <span className="truncate text-muted-foreground text-sm">
            {share.spec.description || intl.formatMessage(m("shares.list.noDescription"))}
          </span>
        </span>
        <span className="hidden w-48 flex-col items-end gap-1 sm:flex">
          <ProtocolBadges spec={share.spec} />
          {quota > 0 || used > 0 ? (
            <span className="text-muted-foreground text-xs">
              {quota > 0
                ? intl.formatMessage(m("shares.list.usedOf"), {
                    used: format.bytes(used, { binary: true }),
                    quota: format.bytes(quota, { binary: true }),
                  })
                : intl.formatMessage(m("shares.list.used"), {
                    used: format.bytes(used, { binary: true }),
                  })}
            </span>
          ) : null}
          {full !== undefined ? (
            <Progress
              value={full * 100}
              className="h-1.5 w-full"
              aria-label={intl.formatMessage(m("shares.list.fullness"), { share: full })}
            />
          ) : null}
        </span>
        <ShareState share={share} />
        <ChevronRight
          className="size-4 shrink-0 text-muted-foreground rtl:rotate-180"
          aria-hidden="true"
        />
      </Link>
    </li>
  );
}

/** Every share the person can see, with the one thing most people come for: adding one. */
function Shares() {
  const intl = useIntl();
  const allowed = usePermission();
  const { shares, isPending, isError, error, refetch } = useShares();
  const [query, setQuery] = useState("");
  const shown = useMemo(() => {
    const q = query.trim().toLowerCase();
    const sorted = [...shares].sort((a, b) => a.spec.name.localeCompare(b.spec.name));
    return q
      ? sorted.filter(
          (s) =>
            s.spec.name.toLowerCase().includes(q) ||
            (s.spec.description ?? "").toLowerCase().includes(q),
        )
      : sorted;
  }, [shares, query]);
  const add = allowed(`${kindNames.share}.create`) ? (
    <Button asChild>
      <Link to={paths.newShare}>
        <Plus aria-hidden="true" />
        {intl.formatMessage(m("shares.list.add"))}
      </Link>
    </Button>
  ) : null;
  return (
    <div className="mx-auto flex max-w-4xl flex-col gap-6">
      <header className="flex flex-wrap items-end justify-between gap-4">
        <div className="flex flex-col gap-1">
          <h1 className="font-semibold text-2xl">{intl.formatMessage(m("shares.list.title"))}</h1>
          <p className="text-muted-foreground">
            {intl.formatMessage(m("shares.list.description"))}
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {allowed(`${kindNames.user}.read`) ? (
            <Button asChild variant="outline">
              <Link to={paths.users}>
                <Users aria-hidden="true" />
                {intl.formatMessage(m("shares.list.users"))}
              </Link>
            </Button>
          ) : null}
          {shares.length > 0 ? add : null}
        </div>
      </header>
      {isPending ? (
        <div className="flex flex-col gap-2">
          <Skeleton className="h-20 w-full" />
          <Skeleton className="h-20 w-full" />
        </div>
      ) : isError ? (
        <ErrorState
          title={intl.formatMessage(m("shares.list.failed"))}
          error={error}
          onRetry={() => void refetch()}
        />
      ) : shares.length === 0 ? (
        <EmptyState
          icon={FolderTree}
          title={intl.formatMessage(m("shares.list.empty"))}
          description={intl.formatMessage(m("shares.list.emptyHelp"))}
          action={add}
        />
      ) : (
        <>
          {shares.length > 6 ? (
            <div className="relative">
              <Search
                className="pointer-events-none absolute start-3 top-1/2 size-4 -translate-y-1/2 text-muted-foreground"
                aria-hidden="true"
              />
              <Input
                type="search"
                className="ps-9"
                value={query}
                onChange={(e) => setQuery(e.target.value)}
                placeholder={intl.formatMessage(m("shares.list.search"))}
                aria-label={intl.formatMessage(m("shares.list.search"))}
              />
            </div>
          ) : null}
          {shown.length === 0 ? (
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("shares.list.noMatch"), { query })}
            </p>
          ) : (
            <ul className="flex flex-col gap-2">
              {shown.map((s) => (
                <ShareRow key={s.id} share={s} />
              ))}
            </ul>
          )}
        </>
      )}
    </div>
  );
}

export default withScreenMessages(Shares);
