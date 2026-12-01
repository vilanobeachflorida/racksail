import { Link } from "@tanstack/react-router";
import { ShieldCheck } from "lucide-react";
import { useIntl } from "react-intl";
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/design/components/ui/display";
import { EmptyState, StatusDot } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useFormat } from "@/lib/format";
import { base, list, type TestRecord, useDestinations, useTests } from "./api";
import { m } from "./ids";
import { BackupsScreen, Gate, ScreenHeader } from "./parts";

/** Integrity checks and restore tests, newest first, with what each found wrong. */
export function TestTable({
  tests,
  label,
  names,
}: {
  tests: readonly TestRecord[];
  label: string;
  /** Destinations' names by ID, to say which each test is of; left out on a destination's own screen. */
  names?: ReadonlyMap<string, string>;
}) {
  const intl = useIntl();
  const f = useFormat();
  return (
    <Table aria-label={label}>
      <TableHeader>
        <TableRow>
          <TableHead>{intl.formatMessage(m("backups.col.started"))}</TableHead>
          {names ? <TableHead>{intl.formatMessage(m("backups.col.destination"))}</TableHead> : null}
          <TableHead>{intl.formatMessage(m("backups.tests.kind"))}</TableHead>
          <TableHead>{intl.formatMessage(m("backups.col.outcome"))}</TableHead>
          <TableHead>{intl.formatMessage(m("backups.tests.read"))}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {tests.map((t) => (
          <TableRow key={t.id}>
            <TableCell className="tabular-nums">
              <span className="flex flex-col">
                <span>{f.dateTime(new Date(t.started))}</span>
                <span className="text-muted-foreground text-xs">
                  {intl.formatMessage(
                    t.manual ? m("backups.tests.manual") : m("backups.tests.monthly"),
                  )}
                </span>
              </span>
            </TableCell>
            {names ? (
              <TableCell>
                <Link
                  to={`${base}/destinations/${t.destination}`}
                  className="hover:underline focus-visible:focus-ring"
                >
                  {names.get(t.destination) ?? t.destination}
                </Link>
              </TableCell>
            ) : null}
            <TableCell>
              {intl.formatMessage(
                t.kind === "check" ? m("backups.tests.check") : m("backups.tests.restore"),
              )}
            </TableCell>
            <TableCell>
              <span className="flex flex-col gap-1">
                <StatusDot
                  status={t.finished ? (t.passed ? "ok" : "error") : "pending"}
                  label={intl.formatMessage(
                    !t.finished
                      ? m("backups.tests.running")
                      : t.passed
                        ? m("backups.test.passed")
                        : m("backups.test.failed"),
                  )}
                />
                {t.message ? (
                  <span className="text-muted-foreground text-xs">{t.message}</span>
                ) : null}
                {list(t.problems).length > 1 ? (
                  <Collapsible>
                    <CollapsibleTrigger className="text-muted-foreground text-xs">
                      {intl.formatMessage(m("backups.run.problems"), {
                        count: list(t.problems).length,
                      })}
                    </CollapsibleTrigger>
                    <CollapsibleContent>
                      <ul className="list-disc ps-5 text-muted-foreground text-xs">
                        {list(t.problems).map((p) => (
                          <li key={p} className="break-all">
                            {p}
                          </li>
                        ))}
                      </ul>
                    </CollapsibleContent>
                  </Collapsible>
                ) : null}
              </span>
            </TableCell>
            <TableCell className="tabular-nums">
              {t.kind === "restore"
                ? intl.formatMessage(m("backups.tests.files"), {
                    count: t.files ?? 0,
                    size: f.bytes(t.bytes ?? 0),
                  })
                : t.bytes
                  ? f.bytes(t.bytes)
                  : f.none}
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}

function Tests() {
  const intl = useIntl();
  const tests = useTests(undefined, 200);
  const destinations = useDestinations();
  const names = new Map(destinations.items.map((d) => [d.id, d.spec.name]));
  const items = list(tests.data?.tests);
  return (
    <Gate
      pending={tests.isPending}
      error={tests.error}
      failed={intl.formatMessage(m("backups.tests.failed"))}
      onRetry={() => void tests.refetch()}
    >
      <div className="mx-auto flex max-w-6xl flex-col gap-6">
        <ScreenHeader
          title={intl.formatMessage(m("backups.tests.title"))}
          description={intl.formatMessage(m("backups.tests.description"))}
          back={{ to: base, label: intl.formatMessage(m("backups.overview.title")) }}
        />
        {items.length === 0 ? (
          <EmptyState
            icon={ShieldCheck}
            title={intl.formatMessage(m("backups.tests.empty"))}
            description={intl.formatMessage(m("backups.tests.emptyHelp"))}
          />
        ) : (
          <TestTable
            tests={items}
            names={names}
            label={intl.formatMessage(m("backups.tests.title"))}
          />
        )}
      </div>
    </Gate>
  );
}

export default function BackupsTests() {
  return (
    <BackupsScreen>
      <Tests />
    </BackupsScreen>
  );
}
