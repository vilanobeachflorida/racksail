import { Gauge } from "lucide-react";
import { useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { usePageTitle } from "@/app/page-title";
import { Progress } from "@/design/components/ui/display";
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
import { useFormat } from "@/lib/format";
import { useAccounts, useCustomers } from "../api";
import { CustomerLink, formatAmount, LabelledSwitch, perOf, useMeterWords } from "../components";
import { m } from "../ids";

/**
 * What every account uses of each of its limits, those closest to their
 * limits first, from the hosting module's last measurements.
 */
export default function Usage() {
  const intl = useIntl();
  const t = intl.formatMessage;
  usePageTitle(t(m("hosting.usage.title")));
  const f = useFormat();
  const meterWords = useMeterWords();
  const customers = useCustomers();
  const accounts = useAccounts();
  const [closeOnly, setCloseOnly] = useState(false);
  const rows = useMemo(() => {
    const out = [];
    for (const c of customers.data ?? []) {
      for (const line of c.status?.usage ?? []) {
        if (line.limit === undefined || (closeOnly && line.level === "ok")) {
          continue;
        }
        out.push({ customer: c, line });
      }
    }
    return out.sort((a, b) => (b.line.percent ?? 0) - (a.line.percent ?? 0));
  }, [customers.data, closeOnly]);

  return (
    <div className="flex flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex flex-col gap-1">
          <h1 className="font-semibold text-2xl">{t(m("hosting.usage.title"))}</h1>
          <p className="text-muted-foreground text-sm">{t(m("hosting.usage.description"))}</p>
        </div>
        <LabelledSwitch checked={closeOnly} onCheckedChange={setCloseOnly}>
          {t(m("hosting.usage.closeOnly"))}
        </LabelledSwitch>
      </header>
      {customers.isPending ? (
        <Skeleton className="h-48" />
      ) : customers.isError ? (
        <ErrorState
          title={t(m("hosting.customers.failed"))}
          error={customers.error}
          onRetry={() => void customers.refetch()}
        />
      ) : rows.length === 0 ? (
        <EmptyState
          icon={Gauge}
          title={t(m("hosting.usage.empty"))}
          description={t(m("hosting.usage.emptyHelp"))}
        />
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{t(m("hosting.customers.account"))}</TableHead>
              <TableHead>{t(m("hosting.usage.meter"))}</TableHead>
              <TableHead>{t(m("hosting.usage.used"))}</TableHead>
              <TableHead className="w-1/4">{t(m("hosting.usage.closeness"))}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows.map(({ customer, line }) => (
              <TableRow key={`${customer.id}/${line.meter}`}>
                <TableCell>
                  <CustomerLink id={customer.id}>
                    {accounts.data?.get(customer.scope.id ?? "")?.spec.name ?? customer.scope.id}
                  </CustomerLink>
                </TableCell>
                <TableCell>{meterWords.title(line.meter, line.title)}</TableCell>
                <TableCell className="tabular-nums">
                  {t(m("hosting.usage.ofLimit"), {
                    used: formatAmount(f, line.value, line.unit),
                    limit: formatAmount(f, line.limit ?? 0, line.unit),
                    per: perOf(line.unit),
                  })}
                </TableCell>
                <TableCell>
                  <div className="flex items-center gap-3">
                    <Progress
                      value={Math.min(100, line.percent ?? 0)}
                      className="flex-1"
                      aria-hidden="true"
                    />
                    <StatusDot
                      status={
                        line.level === "over"
                          ? "error"
                          : line.level === "warning"
                            ? "warning"
                            : "ok"
                      }
                      label={t(m("hosting.usage.percent"), { percent: line.percent ?? 0 })}
                    />
                  </div>
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
    </div>
  );
}
