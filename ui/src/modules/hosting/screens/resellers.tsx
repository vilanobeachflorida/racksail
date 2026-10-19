import { Link } from "@tanstack/react-router";
import { Plus, Store } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { PhaseBadge } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useResellers } from "../api";
import { m } from "../ids";

/**
 * The resellers who sell hosting from this server, with how many accounts
 * each has of what its allocation allows, and where its customers sign in.
 */
export default function Resellers() {
  const intl = useIntl();
  const t = intl.formatMessage;
  const can = usePermission();
  const resellers = useResellers();
  return (
    <div className="flex flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex flex-col gap-1">
          <h1 className="font-semibold text-2xl">{t(m("hosting.resellers.title"))}</h1>
          <p className="text-muted-foreground text-sm">{t(m("hosting.resellers.description"))}</p>
        </div>
        {can("hosting.reseller.create") ? (
          <Button asChild>
            <Link to="/hosting/resellers/new">
              <Plus aria-hidden="true" />
              {t(m("hosting.resellers.new"))}
            </Link>
          </Button>
        ) : null}
      </header>
      {resellers.isPending ? (
        <Skeleton className="h-40" />
      ) : resellers.isError ? (
        <ErrorState
          title={t(m("hosting.resellers.failed"))}
          error={resellers.error}
          onRetry={() => void resellers.refetch()}
        />
      ) : (resellers.data ?? []).length === 0 ? (
        <EmptyState
          icon={Store}
          title={t(m("hosting.resellers.empty"))}
          description={t(m("hosting.resellers.emptyHelp"))}
        />
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{t(m("hosting.resellers.name"))}</TableHead>
              <TableHead>{t(m("hosting.resellers.accounts"))}</TableHead>
              <TableHead>{t(m("hosting.resellers.panel"))}</TableHead>
              <TableHead>{t(m("hosting.resellers.status"))}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {(resellers.data ?? []).map((r) => (
              <TableRow key={r.id}>
                <TableCell>
                  <Link
                    className="font-medium underline-offset-4 hover:underline"
                    to={`/hosting/resellers/${r.id}`}
                  >
                    {r.spec.name}
                  </Link>
                </TableCell>
                <TableCell className="tabular-nums">
                  {r.spec.allocation?.accounts
                    ? t(m("hosting.resellers.accountsOf"), {
                        count: r.status?.accounts ?? 0,
                        limit: r.spec.allocation.accounts,
                      })
                    : (r.status?.accounts ?? 0)}
                </TableCell>
                <TableCell className="font-mono text-xs">
                  {r.spec.branding?.panelHostname ?? ""}
                </TableCell>
                <TableCell>
                  <PhaseBadge phase={r.status?.phase ?? "pending"} />
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
    </div>
  );
}
