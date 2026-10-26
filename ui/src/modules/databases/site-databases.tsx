import { Link } from "@tanstack/react-router";
import { Database, Zap } from "lucide-react";
import { useIntl } from "react-intl";
import { useResourceList } from "@/app/screens/resources/queries";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { useFormat } from "@/lib/format";
import type { ResourceContext } from "@/modules/types";
import { databaseOf, ownerLabel, paths, serverOf, useDatabaseKinds, userOf } from "./api";
import { DatabasesMessages } from "./catalog";
import { m } from "./parts";

/**
 * The databases, users and caches a site was given, which go with it: a
 * site's app asks for them, and Racksail makes them on its servers.
 */
function SiteDatabases({ resource }: ResourceContext) {
  const intl = useIntl();
  const format = useFormat();
  const kinds = useDatabaseKinds();
  const label = [`${ownerLabel}=${resource.id}`];
  const databases = useResourceList(kinds.database, { label });
  const users = useResourceList(kinds.user, { label });
  const caches = useResourceList(kinds.server, { label });
  if (kinds.isPending || databases.isPending || users.isPending || caches.isPending) {
    return <Skeleton className="h-24 w-full" />;
  }
  const failed = databases.error ?? users.error ?? caches.error;
  if (failed) {
    return (
      <ErrorState
        title={intl.formatMessage(m("databases.site.loadFailed"))}
        error={failed}
        onRetry={() => {
          void databases.refetch();
          void users.refetch();
          void caches.refetch();
        }}
      />
    );
  }
  const dbs = (databases.data?.items ?? []).filter((d) => !d.deletedAt);
  const people = (users.data?.items ?? []).filter((u) => !u.deletedAt);
  const servers = (caches.data?.items ?? []).filter((s) => !s.deletedAt);
  if (dbs.length === 0 && servers.length === 0) {
    return (
      <EmptyState
        icon={Database}
        title={intl.formatMessage(m("databases.site.none"))}
        description={intl.formatMessage(m("databases.site.noneHelp"))}
      />
    );
  }
  return (
    <div className="flex flex-col gap-4">
      {dbs.length > 0 ? (
        <section aria-labelledby="site-databases" className="flex flex-col gap-2">
          <h2 id="site-databases" className="font-semibold">
            {intl.formatMessage(m("databases.site.databases"))}
          </h2>
          <ul className="flex flex-col divide-y divide-border rounded-lg border border-border">
            {dbs.map((d) => {
              const { spec, status } = databaseOf(d);
              const user = people.find((u) =>
                (userOf(u).spec.grants ?? []).some((g) => g.database === d.id),
              );
              return (
                <li key={d.id} className="flex flex-wrap items-center justify-between gap-2 p-3">
                  <span className="flex min-w-0 flex-col">
                    <Link to={paths.database(d.id)} className="font-medium hover:underline">
                      <span translate="no">{spec.name}</span>
                    </Link>
                    {user ? (
                      <span className="text-muted-foreground text-sm">
                        {intl.formatMessage(m("databases.site.user"), {
                          user: userOf(user).spec.username,
                        })}
                      </span>
                    ) : null}
                  </span>
                  <span className="text-muted-foreground text-sm">
                    {format.bytes(status.sizeBytes ?? 0)}
                  </span>
                </li>
              );
            })}
          </ul>
        </section>
      ) : null}
      {servers.length > 0 ? (
        <section aria-labelledby="site-caches" className="flex flex-col gap-2">
          <h2 id="site-caches" className="font-semibold">
            {intl.formatMessage(m("databases.site.caches"))}
          </h2>
          <ul className="flex flex-col divide-y divide-border rounded-lg border border-border">
            {servers.map((s) => {
              const { spec, status } = serverOf(s);
              return (
                <li key={s.id} className="flex flex-wrap items-center justify-between gap-2 p-3">
                  <Link
                    to={paths.server(s.id)}
                    className="flex items-center gap-2 font-medium hover:underline"
                  >
                    <Zap className="size-4 text-muted-foreground" aria-hidden="true" />
                    <span translate="no">{spec.name}</span>
                  </Link>
                  {status.socket ? (
                    <code
                      translate="no"
                      className="break-all font-mono text-muted-foreground text-xs"
                    >
                      {status.socket}
                    </code>
                  ) : null}
                </li>
              );
            })}
          </ul>
        </section>
      ) : null}
    </div>
  );
}

export default function SiteDatabasesTab(props: ResourceContext) {
  return (
    <DatabasesMessages>
      <SiteDatabases {...props} />
    </DatabasesMessages>
  );
}
