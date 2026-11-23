import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useIntl } from "react-intl";
import { Field } from "@/design/components/ui/field";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { StatTile } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { useTyped } from "./api";
import { m } from "./ids";
import { AiScreen, formatTokens, Gate, ScreenHeader } from "./parts";

const spans = [0, 2, 5, 11] as const;

function Usage() {
  const intl = useIntl();
  const api = useApi();
  const [months, setMonths] = useState<number>(0);
  const [account, setAccount] = useState("all");
  const accounts = useTyped<{ name?: string }, unknown>("core.account");
  const report = useQuery({
    queryKey: ["ai", "usage", months, account],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/ai/usage", {
          params: { query: { months, ...(account !== "all" ? { account } : {}) } },
        }),
      ),
  });
  const name = (id: string | undefined) =>
    id ? (accounts.items.find((a) => a.id === id)?.spec.name ?? id) : "-";
  const rows = report.data?.rows ?? [];
  return (
    <Gate
      pending={report.isPending}
      error={report.error}
      failed={intl.formatMessage(m("ai.usage.failed"))}
      onRetry={() => void report.refetch()}
    >
      <div className="mx-auto flex max-w-5xl flex-col gap-6">
        <ScreenHeader
          title={intl.formatMessage(m("ai.usage.title"))}
          description={intl.formatMessage(m("ai.usage.description"))}
          back={{ to: "/ai", label: intl.formatMessage(m("ai.overview.title")) }}
        />
        <div className="flex flex-wrap gap-4">
          <Field label={intl.formatMessage(m("ai.usage.since"))} className="w-56">
            <Select value={String(months)} onValueChange={(v) => setMonths(Number(v))}>
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {spans.map((n) => (
                  <SelectItem key={n} value={String(n)}>
                    {intl.formatMessage(m("ai.usage.months"), { count: n + 1 })}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </Field>
          {accounts.items.length > 0 ? (
            <Field label={intl.formatMessage(m("ai.usage.account"))} className="w-64">
              <Select value={account} onValueChange={setAccount}>
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="all">{intl.formatMessage(m("ai.usage.everyone"))}</SelectItem>
                  {accounts.items.map((a) => (
                    <SelectItem key={a.id} value={a.id}>
                      {a.spec.name ?? a.id}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </Field>
          ) : null}
        </div>
        {report.data ? (
          <div className="grid gap-4 sm:grid-cols-2">
            <StatTile
              label={intl.formatMessage(m("ai.usage.total"))}
              value={formatTokens(intl, report.data.total)}
            />
            {report.data.budget !== undefined ? (
              <StatTile
                label={intl.formatMessage(m("ai.usage.budgetTitle"))}
                value={formatTokens(intl, report.data.budget)}
              />
            ) : null}
          </div>
        ) : null}
        {rows.length === 0 ? (
          <p className="text-muted-foreground text-sm">{intl.formatMessage(m("ai.usage.empty"))}</p>
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{intl.formatMessage(m("ai.usage.col.user"))}</TableHead>
                <TableHead>{intl.formatMessage(m("ai.usage.col.account"))}</TableHead>
                <TableHead>{intl.formatMessage(m("ai.usage.col.model"))}</TableHead>
                <TableHead className="text-end">
                  {intl.formatMessage(m("ai.usage.col.answers"))}
                </TableHead>
                <TableHead className="text-end">
                  {intl.formatMessage(m("ai.usage.col.input"))}
                </TableHead>
                <TableHead className="text-end">
                  {intl.formatMessage(m("ai.usage.col.output"))}
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((r) => (
                <TableRow key={`${r.user}:${r.account ?? ""}:${r.provider}/${r.model}`}>
                  <TableCell className="font-mono text-xs">{r.user}</TableCell>
                  <TableCell>{name(r.account)}</TableCell>
                  <TableCell className="font-mono text-xs">{`${r.provider}/${r.model}`}</TableCell>
                  <TableCell className="text-end">{intl.formatNumber(r.answers)}</TableCell>
                  <TableCell className="text-end">{formatTokens(intl, r.input)}</TableCell>
                  <TableCell className="text-end">{formatTokens(intl, r.output)}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </div>
    </Gate>
  );
}

export default function AiUsage() {
  return (
    <AiScreen>
      <Usage />
    </AiScreen>
  );
}
