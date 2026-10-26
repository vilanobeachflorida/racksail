import { useQuery, useQueryClient } from "@tanstack/react-query";
import { CircleCheck, CircleHelp, CircleX, RefreshCw, TriangleAlert, Wrench } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { Badge } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import { cn } from "@/lib/utils";
import {
  checkDeliverability,
  type DeliverabilityCheck,
  type ExpectedRecord,
  type Fix,
  fixDeliverability,
  kinds,
  type RecordCheck,
} from "./api";
import { t } from "./messages";
import { CopyButton, Section, useMailFlow } from "./parts";

const stateIcons = {
  pass: { icon: CircleCheck, className: "text-success" },
  warn: { icon: TriangleAlert, className: "text-warning" },
  fail: { icon: CircleX, className: "text-danger" },
  unknown: { icon: CircleHelp, className: "text-muted-foreground" },
} as const;

/** A check's outcome as an icon and its word, so it never rests on color alone. */
function CheckState({ state }: { state: DeliverabilityCheck["state"] }) {
  const intl = useIntl();
  const s = stateIcons[state] ?? stateIcons.unknown;
  const Icon = s.icon;
  return (
    <span className="inline-flex items-center gap-1.5 text-sm">
      <Icon className={cn("size-4 shrink-0", s.className)} aria-hidden="true" />
      {intl.formatMessage(t("mail.check.state"), { state })}
    </span>
  );
}

/**
 * What a check found, in the reader's language: the catalog words each
 * code the server gives, with its values, and the server's English stands
 * in for a code this catalog doesn't have.
 */
function useCheckDetail(): (check: DeliverabilityCheck) => string {
  const intl = useIntl();
  return (check) => {
    const id = `mail.check.detail.${check.code}`;
    if (!check.code || !Object.hasOwn(intl.messages, id)) {
      return check.detail;
    }
    // Counts come as text; plurals need them as numbers.
    const values = Object.fromEntries(
      Object.entries(check.params ?? {}).map(([k, v]) => [k, /^\d+$/.test(v) ? Number(v) : v]),
    );
    return intl.formatMessage({ id }, values);
  };
}

/**
 * The DNS records a domain needs: where each is kept, its value to copy,
 * and, once checked, whether the world sees it.
 */
export function RecordsTable({
  records,
  checked,
}: {
  records: readonly (ExpectedRecord | RecordCheck)[];
  /** Whether the records were checked against the world, so found means something. */
  checked?: boolean;
}) {
  const intl = useIntl();
  if (records.length === 0) {
    return (
      <p className="text-muted-foreground text-sm">{intl.formatMessage(t("mail.records.empty"))}</p>
    );
  }
  return (
    <Table aria-label={intl.formatMessage(t("mail.records.title"))}>
      <TableHeader>
        <TableRow>
          <TableHead>{intl.formatMessage(t("mail.records.column.name"))}</TableHead>
          <TableHead>{intl.formatMessage(t("mail.records.column.type"))}</TableHead>
          <TableHead>{intl.formatMessage(t("mail.records.column.value"))}</TableHead>
          <TableHead>{intl.formatMessage(t("mail.records.column.purpose"))}</TableHead>
          <TableHead>{intl.formatMessage(t("mail.records.column.kept"))}</TableHead>
          {checked ? (
            <TableHead>{intl.formatMessage(t("mail.records.column.found"))}</TableHead>
          ) : null}
        </TableRow>
      </TableHeader>
      <TableBody>
        {records.map((r) => {
          const found = "found" in r ? r.found : undefined;
          return (
            <TableRow key={`${r.name} ${r.type} ${r.value}`}>
              <TableCell className="break-all font-mono text-xs">{r.name}</TableCell>
              <TableCell className="font-mono text-xs">{r.type}</TableCell>
              <TableCell className="max-w-96">
                <span className="flex items-start gap-1">
                  <span className="min-w-0 break-all font-mono text-xs">{r.value}</span>
                  <CopyButton
                    value={r.value}
                    label={intl.formatMessage(t("mail.records.copy"), {
                      name: r.name,
                      type: r.type,
                    })}
                  />
                </span>
              </TableCell>
              <TableCell className="text-sm">
                {intl.formatMessage(t("mail.records.purpose"), {
                  // A message's choices can't have hyphens in their names.
                  purpose: r.purpose.replaceAll("-", "_"),
                })}
              </TableCell>
              <TableCell className="text-sm">
                {r.conflict ? (
                  <span className="flex flex-col gap-0.5">
                    <Badge variant="danger">{intl.formatMessage(t("mail.records.conflict"))}</Badge>
                    <span className="text-muted-foreground text-xs">{r.conflict}</span>
                  </span>
                ) : r.managed ? (
                  intl.formatMessage(t("mail.records.here"))
                ) : (
                  intl.formatMessage(t("mail.records.elsewhere"))
                )}
              </TableCell>
              {checked ? (
                <TableCell className="text-sm">
                  {found ? (
                    <CheckState state="pass" />
                  ) : "error" in r && r.error ? (
                    <span className="text-muted-foreground text-xs">{r.error}</span>
                  ) : (
                    <span className="flex flex-col gap-0.5">
                      <CheckState state="fail" />
                      {"answers" in r && (r.answers ?? []).length > 0 ? (
                        <span className="break-all text-muted-foreground text-xs">
                          {intl.formatMessage(t("mail.records.answers"), {
                            answers: (r.answers ?? []).join(", "),
                          })}
                        </span>
                      ) : null}
                    </span>
                  )}
                </TableCell>
              ) : null}
            </TableRow>
          );
        })}
      </TableBody>
    </Table>
  );
}

/**
 * A domain's deliverability checklist, checked against the world when it
 * shows: each check with what was found, and the fix the panel can make,
 * previewed before it applies.
 */
export function Checklist({ domain }: { domain: string }) {
  const intl = useIntl();
  const api = useApi();
  const f = useFormat();
  const allowed = usePermission();
  const queryClient = useQueryClient();
  const detail = useCheckDetail();
  const key = ["mail", "deliverability", domain];
  const report = useQuery({
    queryKey: key,
    queryFn: () => checkDeliverability(api, domain),
    staleTime: 60_000,
  });
  const flow = useMailFlow({
    onApplied: () => void queryClient.invalidateQueries({ queryKey: key }),
  });
  const fix = (what: Fix) =>
    void flow.preview(intl.formatMessage(t("mail.check.fix"), { fix: what }), {
      send: (options) => fixDeliverability(api, domain, what, options),
    });
  if (report.isPending) {
    return (
      <div className="flex flex-col gap-3" aria-busy="true">
        <Skeleton className="h-8 w-64" />
        <Skeleton className="h-40 w-full" />
      </div>
    );
  }
  if (report.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(t("mail.check.loadFailed"))}
        error={report.error}
        onRetry={() => void report.refetch()}
      />
    );
  }
  const r = report.data;
  const mayFix = allowed(`${kinds.domain}.update`);
  const checks = r.checks ?? [];
  const records = checks.find((c) => c.id === "records")?.records ?? [];
  return (
    <div className="flex flex-col gap-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-col gap-0.5">
          <p className="font-semibold text-lg">
            {intl.formatMessage(t("mail.check.score"), { score: r.score })}
          </p>
          <p className="text-muted-foreground text-sm">
            {r.address ? intl.formatMessage(t("mail.check.address"), { address: r.address }) : null}{" "}
            {intl.formatMessage(t("mail.check.checkedAt"), {
              time: f.dateTime(new Date(r.checkedAt)),
            })}
          </p>
        </div>
        <Button variant="outline" onClick={() => void report.refetch()} busy={report.isFetching}>
          <RefreshCw aria-hidden="true" />
          {intl.formatMessage(t("mail.check.again"))}
        </Button>
      </div>
      <ul className="flex flex-col divide-y divide-border rounded-lg border border-border bg-card">
        {checks.map((c) => (
          <li key={c.id} className="flex flex-wrap items-start justify-between gap-3 p-4">
            <div className="flex min-w-0 flex-1 flex-col gap-1">
              <div className="flex flex-wrap items-center gap-3">
                <span className="font-medium">
                  {intl.formatMessage(t("mail.check.title"), { check: c.id })}
                </span>
                <CheckState state={c.state} />
              </div>
              <p className="text-muted-foreground text-sm">{detail(c)}</p>
            </div>
            {c.fix && mayFix ? (
              <Button variant="outline" size="sm" onClick={() => fix(c.fix as Fix)}>
                <Wrench aria-hidden="true" />
                {intl.formatMessage(t("mail.check.fix"), { fix: c.fix })}
              </Button>
            ) : null}
          </li>
        ))}
      </ul>
      <Section
        title={intl.formatMessage(t("mail.records.title"))}
        description={intl.formatMessage(t("mail.records.description"))}
      >
        <RecordsTable records={records} checked />
      </Section>
      {flow.dialog}
    </div>
  );
}
