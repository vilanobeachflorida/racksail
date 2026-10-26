import { Link } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState, StatusDot } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import type { ResourceContext } from "@/modules/types";
import { useAccess } from "./api";
import { HomeMessages } from "./catalog";
import { m } from "./parts";

/**
 * Who may use an app behind sign-in or sign in to an OpenID Connect app:
 * everyone whose role reaches the whole server, and those it was given to
 * with a grant on the app, which their user's page adds.
 */
function Access({ resource }: ResourceContext) {
  const intl = useIntl();
  const access = useAccess(resource.id);
  if (access.isPending) {
    return <Skeleton className="h-32 w-full" />;
  }
  if (access.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("home.access.failed"))}
        error={access.error}
        onRetry={() => void access.refetch()}
      />
    );
  }
  const people = access.data.people ?? [];
  return (
    <div className="flex flex-col gap-4">
      <p className="text-sm">
        {intl.formatMessage(m("home.access.lead"), {
          permission: access.data.permission,
        })}
      </p>
      {people.length === 0 ? (
        <EmptyState title={intl.formatMessage(m("home.access.none"))} />
      ) : null}
      {people.length > 0 ? (
        <Table aria-label={intl.formatMessage(m("home.access.title"))}>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("home.access.person"))}</TableHead>
              <TableHead>{intl.formatMessage(m("home.access.access"))}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {people.map((p) => (
              <TableRow key={p.user}>
                <TableCell>
                  <Link
                    to={`/users/${encodeURIComponent(p.user)}`}
                    className="font-medium hover:underline"
                  >
                    {p.name || p.username}
                  </Link>
                  {p.name ? <span className="ml-2 text-muted-foreground">{p.username}</span> : null}
                </TableCell>
                <TableCell>
                  <StatusDot
                    status={p.disabled ? "off" : p.access === "none" ? "unknown" : "ok"}
                    label={intl.formatMessage(
                      p.disabled
                        ? m("home.access.disabled")
                        : p.access === "admin"
                          ? m("home.access.admin")
                          : p.access === "granted"
                            ? m("home.access.granted")
                            : m("home.access.noAccess"),
                    )}
                  />
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      ) : null}
    </div>
  );
}

export default function AccessTab(props: ResourceContext) {
  return (
    <HomeMessages>
      <Access {...props} />
    </HomeMessages>
  );
}
