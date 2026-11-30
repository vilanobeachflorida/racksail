import { CircleCheck } from "lucide-react";
import { type MessageDescriptor, useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import { useResourceChanges } from "@/app/screens/resources/actions";
import type { Resource } from "@/app/screens/resources/kinds";
import { When } from "@/app/screens/resources/values";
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
import { useFormat } from "@/lib/format";
import { type Customer, customerState, useAccounts, useCustomers } from "../api";
import {
  CustomerLink,
  CustomerStateBadges,
  type MeterWords,
  useHostingKind,
  useMeterWords,
} from "../components";
import { m } from "../ids";

/** Why an account is held back: its suspension, its termination or its throttle. */
function why(
  c: Customer,
  t: (d: MessageDescriptor, v?: Record<string, string | number>) => string,
  meterWords: MeterWords,
): string {
  const over = (meter: string) =>
    t(m("hosting.suspensions.overLimit"), {
      what: meterWords.title(meter, c.status?.usage?.find((l) => l.meter === meter)?.title),
    });
  const s = c.spec.suspension;
  if (s) {
    if (s.message) {
      return s.message;
    }
    return s.automatic && s.meter ? over(s.meter) : t(m("hosting.reason"), { reason: s.reason });
  }
  if (c.spec.termination) {
    return c.spec.termination.reason || t(m("hosting.suspensions.noReason"));
  }
  // Racksail says which limit it slowed an account down for in the
  // person's words, whatever reason an older version wrote.
  const throttle = c.spec.throttle;
  if (throttle?.automatic && throttle.meter) {
    return over(throttle.meter);
  }
  return throttle?.reason || t(m("hosting.suspensions.noReason"));
}

/**
 * Every account held back: suspended, terminated and waiting to be
 * removed, or slowed down, with why and since when, and what lets it go.
 */
export default function Suspensions() {
  const intl = useIntl();
  const t = intl.formatMessage;
  usePageTitle(t(m("hosting.suspensions.title")));
  const meterWords = useMeterWords();
  const f = useFormat();
  const can = usePermission();
  const customers = useCustomers();
  const accounts = useAccounts();
  const kind = useHostingKind("hosting.customer");
  const changes = useResourceChanges();
  const held = (customers.data ?? []).filter(
    (c) => customerState(c) !== "active" || c.spec.throttle,
  );
  const release = (c: Customer) => {
    const state = customerState(c);
    const name =
      state === "suspended" ? "unsuspend" : state === "terminated" ? "reinstate" : "unthrottle";
    const action = kind?.actions?.find((a) => a.name === name);
    if (kind && action) {
      changes.launch({ kind, resources: [c as unknown as Resource], action });
    }
    return name;
  };
  const releaseName = (c: Customer) => {
    const state = customerState(c);
    return state === "suspended"
      ? "unsuspend"
      : state === "terminated"
        ? "reinstate"
        : "unthrottle";
  };
  return (
    <div className="flex flex-col gap-6">
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{t(m("hosting.suspensions.title"))}</h1>
        <p className="text-muted-foreground text-sm">{t(m("hosting.suspensions.description"))}</p>
      </header>
      {customers.isPending ? (
        <Skeleton className="h-40" />
      ) : customers.isError ? (
        <ErrorState
          title={t(m("hosting.customers.failed"))}
          error={customers.error}
          onRetry={() => void customers.refetch()}
        />
      ) : held.length === 0 ? (
        <EmptyState
          icon={CircleCheck}
          title={t(m("hosting.suspensions.empty"))}
          description={t(m("hosting.suspensions.emptyHelp"))}
        />
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{t(m("hosting.customers.account"))}</TableHead>
              <TableHead>{t(m("hosting.customers.state"))}</TableHead>
              <TableHead>{t(m("hosting.suspensions.why"))}</TableHead>
              <TableHead>{t(m("hosting.suspensions.since"))}</TableHead>
              <TableHead>{t(m("hosting.suspensions.removed"))}</TableHead>
              <TableHead>
                <span className="sr-only">{t(m("hosting.suspensions.actions"))}</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {held.map((c) => (
              <TableRow key={c.id}>
                <TableCell>
                  <CustomerLink id={c.id}>
                    {accounts.data?.get(c.scope.id ?? "")?.spec.name ?? c.scope.id}
                  </CustomerLink>
                </TableCell>
                <TableCell>
                  <CustomerStateBadges customer={c} />
                </TableCell>
                <TableCell className="max-w-xs">{why(c, t, meterWords)}</TableCell>
                <TableCell>
                  <When time={c.status?.suspendedAt ?? c.status?.throttledAt} />
                </TableCell>
                <TableCell>
                  {c.status?.removeAt ? f.date(new Date(c.status.removeAt)) : f.none}
                </TableCell>
                <TableCell className="text-end">
                  {can(`hosting.customer.${releaseName(c)}`) ? (
                    <Button size="sm" variant="outline" onClick={() => release(c)}>
                      {t(m("hosting.action"), { action: releaseName(c) })}
                    </Button>
                  ) : null}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
      {changes.dialog}
    </div>
  );
}
