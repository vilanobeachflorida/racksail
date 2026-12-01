import { Link } from "@tanstack/react-router";
import { Package, Plus } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { Badge } from "@/design/components/ui/display";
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
import { joinDetails } from "@/design/words";
import { useFormat } from "@/lib/format";
import { type Plan, usePlans, useResellers } from "../api";
import { formatAmount } from "../components";
import { m } from "../ids";

/** What a plan gives, in a few words: its disk space, sites and memory. */
export function PlanHighlights({ plan }: { plan: Plan }) {
  const intl = useIntl();
  const f = useFormat();
  const limits = plan.spec.limits ?? {};
  const parts: string[] = [];
  if (limits["hosting.disk"] !== undefined) {
    parts.push(
      intl.formatMessage(m("hosting.plans.disk"), {
        size: formatAmount(f, limits["hosting.disk"], "bytes"),
      }),
    );
  }
  if (limits["web.sites"] !== undefined) {
    parts.push(intl.formatMessage(m("hosting.plans.sites"), { count: limits["web.sites"] }));
  }
  if (plan.spec.resources?.memory) {
    parts.push(
      intl.formatMessage(m("hosting.plans.memory"), {
        size: f.bytes(plan.spec.resources.memory, { binary: true }),
      }),
    );
  }
  return <span className="text-muted-foreground text-sm">{joinDetails(intl, parts)}</span>;
}

/**
 * The plans the person sells: the server's for admins, their own for
 * resellers, each with what it gives and how many accounts are on it.
 */
export default function Plans() {
  const intl = useIntl();
  const t = intl.formatMessage;
  const can = usePermission();
  const plans = usePlans();
  const resellers = useResellers();
  const sellers = new Map((resellers.data ?? []).map((r) => [r.id, r.spec.name]));

  return (
    <div className="flex flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex flex-col gap-1">
          <h1 className="font-semibold text-2xl">{t(m("hosting.nav.plans"))}</h1>
          <p className="text-muted-foreground text-sm">{t(m("hosting.plans.description"))}</p>
        </div>
        {can("hosting.plan.create") ? (
          <Button asChild>
            <Link to="/hosting/plans/new">
              <Plus aria-hidden="true" />
              {t(m("hosting.plans.new"))}
            </Link>
          </Button>
        ) : null}
      </header>
      {plans.isPending ? (
        <Skeleton className="h-48" />
      ) : plans.isError ? (
        <ErrorState
          title={t(m("hosting.plans.failed"))}
          error={plans.error}
          onRetry={() => void plans.refetch()}
        />
      ) : (plans.data ?? []).length === 0 ? (
        <EmptyState
          icon={Package}
          title={t(m("hosting.plans.empty"))}
          description={t(m("hosting.plans.emptyHelp"))}
        />
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{t(m("hosting.plans.name"))}</TableHead>
              <TableHead>{t(m("hosting.plans.gives"))}</TableHead>
              <TableHead>{t(m("hosting.plans.seller"))}</TableHead>
              <TableHead className="text-end">{t(m("hosting.plans.accounts"))}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {(plans.data ?? []).map((p) => (
              <TableRow key={p.id}>
                <TableCell>
                  <Link
                    className="font-medium underline-offset-4 hover:underline"
                    to={`/hosting/plans/${p.id}`}
                  >
                    {p.spec.name}
                  </Link>
                  <span className="ms-2 font-mono text-muted-foreground text-xs">
                    {p.spec.code}
                  </span>
                  {p.spec.retired ? (
                    <Badge variant="outline" className="ms-2">
                      {t(m("hosting.plans.retired"))}
                    </Badge>
                  ) : null}
                </TableCell>
                <TableCell>
                  <PlanHighlights plan={p} />
                </TableCell>
                <TableCell>
                  {p.scope.level === "reseller"
                    ? (sellers.get(p.scope.id ?? "") ?? p.scope.id)
                    : t(m("hosting.plans.server"))}
                </TableCell>
                <TableCell className="text-end tabular-nums">{p.status?.accounts ?? 0}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
    </div>
  );
}
