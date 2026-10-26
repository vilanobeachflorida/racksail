import { useQuery } from "@tanstack/react-query";
import { ChartColumn } from "lucide-react";
import { Fragment, useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Field } from "@/design/components/ui/field";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState, StatTile } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/design/components/ui/tabs";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import { type DMARCReport, dmarcReports, type TLSReport, tlsReports } from "./api";
import { t } from "./messages";

const ranges = [7, 30, 90] as const;
type Range = (typeof ranges)[number];

/** When a range of days back from now starts, as the API takes it. */
function since(days: Range): string {
  return new Date(Date.now() - days * 86_400_000).toISOString();
}

/** The time a report covers. */
function Period({ begin, end }: { begin: string; end: string }) {
  const intl = useIntl();
  const f = useFormat();
  return (
    <span className="whitespace-nowrap">
      {intl.formatMessage(t("mail.reports.period"), {
        begin: f.date(new Date(begin)),
        end: f.date(new Date(end)),
      })}
    </span>
  );
}

/** A button that shows or hides a report's details. */
function Toggle({ open, onClick, name }: { open: boolean; onClick: () => void; name: string }) {
  const intl = useIntl();
  return (
    <Button variant="link" size="sm" aria-expanded={open} onClick={onClick}>
      {intl.formatMessage(open ? t("mail.reports.hide") : t("mail.reports.show"), { name })}
    </Button>
  );
}

function DMARCTable({ reports }: { reports: readonly DMARCReport[] }) {
  const intl = useIntl();
  const f = useFormat();
  const [open, setOpen] = useState<string | null>(null);
  return (
    <Table aria-label={intl.formatMessage(t("mail.reports.dmarc"))}>
      <TableHeader>
        <TableRow>
          <TableHead>{intl.formatMessage(t("mail.reports.column.org"))}</TableHead>
          <TableHead>{intl.formatMessage(t("mail.reports.column.period"))}</TableHead>
          <TableHead className="text-end">
            {intl.formatMessage(t("mail.reports.column.messages"))}
          </TableHead>
          <TableHead className="text-end">
            {intl.formatMessage(t("mail.reports.column.failed"))}
          </TableHead>
          <TableHead>{intl.formatMessage(t("mail.reports.column.policy"))}</TableHead>
          <TableHead>
            <span className="sr-only">{intl.formatMessage(t("mail.reports.column.details"))}</span>
          </TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {reports.map((r) => (
          <Fragment key={r.id}>
            <TableRow>
              <TableCell className="break-all">{r.org}</TableCell>
              <TableCell>
                <Period begin={r.begin} end={r.end} />
              </TableCell>
              <TableCell className="text-end tabular-nums">{f.number(r.messages)}</TableCell>
              <TableCell className="text-end tabular-nums">{f.number(r.failed)}</TableCell>
              <TableCell>
                {r.policy
                  ? intl.formatMessage(t("mail.domain.dmarcPolicy"), { policy: r.policy })
                  : null}
              </TableCell>
              <TableCell className="text-end">
                <Toggle
                  open={open === r.id}
                  onClick={() => setOpen(open === r.id ? null : r.id)}
                  name={r.org}
                />
              </TableCell>
            </TableRow>
            {open === r.id ? (
              <TableRow>
                <TableCell colSpan={6} className="bg-surface-sunken">
                  <p className="mb-2 font-medium text-sm">
                    {intl.formatMessage(t("mail.reports.sources"))}
                  </p>
                  <ul className="flex flex-col gap-1 text-sm">
                    {(r.rows ?? []).map((row) => (
                      <li key={`${row.sourceIp} ${row.dkim} ${row.spf} ${row.headerFrom}`}>
                        {intl.formatMessage(t("mail.reports.source"), {
                          count: row.count,
                          ip: row.sourceIp,
                          dkim: row.dkim ?? "",
                          spf: row.spf ?? "",
                          disposition: row.disposition ?? "none",
                        })}
                      </li>
                    ))}
                  </ul>
                </TableCell>
              </TableRow>
            ) : null}
          </Fragment>
        ))}
      </TableBody>
    </Table>
  );
}

function TLSTable({ reports }: { reports: readonly TLSReport[] }) {
  const intl = useIntl();
  const f = useFormat();
  const [open, setOpen] = useState<string | null>(null);
  return (
    <Table aria-label={intl.formatMessage(t("mail.reports.tls"))}>
      <TableHeader>
        <TableRow>
          <TableHead>{intl.formatMessage(t("mail.reports.column.org"))}</TableHead>
          <TableHead>{intl.formatMessage(t("mail.reports.column.period"))}</TableHead>
          <TableHead className="text-end">
            {intl.formatMessage(t("mail.reports.column.connections"))}
          </TableHead>
          <TableHead className="text-end">
            {intl.formatMessage(t("mail.reports.column.failed"))}
          </TableHead>
          <TableHead>{intl.formatMessage(t("mail.reports.column.policy"))}</TableHead>
          <TableHead>
            <span className="sr-only">{intl.formatMessage(t("mail.reports.column.details"))}</span>
          </TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {reports.map((r) => (
          <Fragment key={r.id}>
            <TableRow>
              <TableCell className="break-all">{r.org}</TableCell>
              <TableCell>
                <Period begin={r.begin} end={r.end} />
              </TableCell>
              <TableCell className="text-end tabular-nums">
                {f.number(r.successful + r.failed)}
              </TableCell>
              <TableCell className="text-end tabular-nums">{f.number(r.failed)}</TableCell>
              <TableCell>
                {r.policyType
                  ? intl.formatMessage(t("mail.reports.tlsPolicy"), {
                      // A message's choices can't have hyphens in their names.
                      policy: r.policyType.replaceAll("-", "_"),
                    })
                  : null}
              </TableCell>
              <TableCell className="text-end">
                {(r.failures ?? []).length > 0 ? (
                  <Toggle
                    open={open === r.id}
                    onClick={() => setOpen(open === r.id ? null : r.id)}
                    name={r.org}
                  />
                ) : null}
              </TableCell>
            </TableRow>
            {open === r.id ? (
              <TableRow>
                <TableCell colSpan={6} className="bg-surface-sunken">
                  <p className="mb-2 font-medium text-sm">
                    {intl.formatMessage(t("mail.reports.failures"))}
                  </p>
                  <ul className="flex flex-col gap-1 text-sm">
                    {(r.failures ?? []).map((x) => (
                      <li key={`${x.resultType} ${x.sendingIp} ${x.receivingMx}`}>
                        {intl.formatMessage(t("mail.reports.failure"), {
                          count: x.count,
                          ip: x.sendingIp ?? "",
                          mx: x.receivingMx ?? "",
                          result: x.resultType.replaceAll("-", "_"),
                        })}
                      </li>
                    ))}
                  </ul>
                </TableCell>
              </TableRow>
            ) : null}
          </Fragment>
        ))}
      </TableBody>
    </Table>
  );
}

/**
 * What receivers reported about a domain's mail: DMARC reports on who sent
 * mail bearing it and whether it passed, and TLS reports on reaching this
 * server for it.
 */
export function ReportsView({ domain }: { domain: string }) {
  const intl = useIntl();
  const api = useApi();
  const f = useFormat();
  const [range, setRange] = useState<Range>(30);
  const from = useMemo(() => since(range), [range]);
  const dmarc = useQuery({
    queryKey: ["mail", "reports", "dmarc", domain, range],
    queryFn: () => dmarcReports(api, domain, from),
  });
  const tls = useQuery({
    queryKey: ["mail", "reports", "tls", domain, range],
    queryFn: () => tlsReports(api, domain, from),
  });
  const messages = (dmarc.data ?? []).reduce((n, r) => n + r.messages, 0);
  const failed = (dmarc.data ?? []).reduce((n, r) => n + r.failed, 0);
  const connections = (tls.data ?? []).reduce((n, r) => n + r.successful + r.failed, 0);
  const tlsFailed = (tls.data ?? []).reduce((n, r) => n + r.failed, 0);
  const empty = (
    <EmptyState
      icon={ChartColumn}
      title={intl.formatMessage(t("mail.reports.empty"))}
      description={intl.formatMessage(t("mail.reports.emptyHelp"))}
    />
  );
  return (
    <div className="flex flex-col gap-4">
      <Field label={intl.formatMessage(t("mail.reports.range"))} className="max-w-xs">
        {(control) => (
          <Select value={String(range)} onValueChange={(v) => setRange(Number(v) as Range)}>
            <SelectTrigger {...control}>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {ranges.map((d) => (
                <SelectItem key={d} value={String(d)}>
                  {intl.formatMessage(t("mail.reports.days"), { days: d })}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        )}
      </Field>
      <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <StatTile
          label={intl.formatMessage(t("mail.reports.statMessages"))}
          value={f.number(messages)}
        />
        <StatTile
          label={intl.formatMessage(t("mail.reports.statFailed"))}
          value={
            messages > 0
              ? f.percent(failed / messages)
              : intl.formatMessage(t("mail.reports.noShare"))
          }
        />
        <StatTile
          label={intl.formatMessage(t("mail.reports.statConnections"))}
          value={f.number(connections)}
        />
        <StatTile
          label={intl.formatMessage(t("mail.reports.statTLSFailed"))}
          value={
            connections > 0
              ? f.percent(tlsFailed / connections)
              : intl.formatMessage(t("mail.reports.noShare"))
          }
        />
      </div>
      <Tabs defaultValue="dmarc" className="flex flex-col">
        <TabsList>
          <TabsTrigger value="dmarc">{intl.formatMessage(t("mail.reports.dmarc"))}</TabsTrigger>
          <TabsTrigger value="tls">{intl.formatMessage(t("mail.reports.tls"))}</TabsTrigger>
        </TabsList>
        <TabsContent value="dmarc">
          {dmarc.isPending ? (
            <Skeleton className="h-40 w-full" />
          ) : dmarc.isError ? (
            <ErrorState
              title={intl.formatMessage(t("mail.reports.loadFailed"))}
              error={dmarc.error}
              onRetry={() => void dmarc.refetch()}
            />
          ) : (dmarc.data ?? []).length === 0 ? (
            empty
          ) : (
            <DMARCTable reports={dmarc.data ?? []} />
          )}
        </TabsContent>
        <TabsContent value="tls">
          {tls.isPending ? (
            <Skeleton className="h-40 w-full" />
          ) : tls.isError ? (
            <ErrorState
              title={intl.formatMessage(t("mail.reports.loadFailed"))}
              error={tls.error}
              onRetry={() => void tls.refetch()}
            />
          ) : (tls.data ?? []).length === 0 ? (
            empty
          ) : (
            <TLSTable reports={tls.data ?? []} />
          )}
        </TabsContent>
      </Tabs>
    </div>
  );
}
