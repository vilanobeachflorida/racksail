import { Link } from "@tanstack/react-router";
import { FileSearch, ScrollText, ShieldAlert, Sparkles, Undo2 } from "lucide-react";
import { lazy, Suspense, useState } from "react";
import { useIntl } from "react-intl";
import { useModules } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { Badge } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { type Status, StatusDot } from "@/design/components/ui/states";
import { cn } from "@/lib/utils";
import type { Card, Finding, Report } from "./api";
import { m } from "./ids";
import { safeHref } from "./markdown";

const ChartCard = lazy(() => import("./chart-card"));

/** What the person can do about a card that waits for them. */
export interface CardActions {
  /** Whether the card's tool call still waits for them. */
  waiting: boolean;
  busy: boolean;
  onApprove: () => void;
  onDeny: () => void;
  /** Asks the assistant to explain a line of a log the card shows. */
  onExplain: (line: string) => void;
}

const findingStatus: Record<Finding["status"], Status> = {
  ok: "ok",
  warning: "warning",
  problem: "error",
  skipped: "off",
};

const reportTone = {
  ok: "success",
  warning: "warning",
  problem: "danger",
  unknown: "neutral",
} as const;

const frame = "flex flex-col gap-2 rounded-md border border-border bg-background p-3 text-sm";

/** A link to a page of the panel, or nothing for anywhere else. */
function PanelLink({ to, children }: { to: string; children: string }) {
  const target = safeHref(to);
  if (!target?.internal) {
    return null;
  }
  return (
    <Link to={target.href} className="text-primary text-sm underline underline-offset-2">
      {children}
    </Link>
  );
}

type Params = Record<string, string> | undefined;

/** What a report's summary says, as the code of its words: from its status and counts. */
function summaryCode(report: Report): string {
  switch (report.status) {
    case "problem":
      return report.warnings > 0 ? "problems_and_warnings" : "problems";
    case "warning":
      return "warnings";
    default:
      return report.status;
  }
}

/**
 * Words a report in the reader's language from its codes, as
 * ai.report.title.<code>, ai.report.summary.<code>, ai.report.what.<what>
 * and ai.report.fact.<code>, keeping the English the API sent for any code
 * this catalog doesn't know, such as a report from an older panel.
 */
export function useReportWords() {
  const intl = useIntl();
  const modules = useModules();
  const values = (params: Params) =>
    Object.fromEntries(
      Object.entries(params ?? {}).map(([k, v]): [string, string | number | Date] => {
        if (k === "date") {
          return [k, new Date(v)];
        }
        if (k === "module") {
          const module = modules.find((x) => x.id === v);
          return [k, module ? intl.formatMessage(module.name) : v];
        }
        // Counts come as text; plurals need them as numbers.
        return [k, /^\d+$/.test(v) ? Number(v) : v];
      }),
    );
  const say = (id: string, params: Params): string | null =>
    Object.hasOwn(intl.messages, id) ? intl.formatMessage({ id }, values(params)) : null;
  return {
    title: (r: Report) => say(`ai.report.title.${r.code}`, r.params) ?? r.title,
    // A report without a code is an older panel's, which may not count.
    summary: (r: Report) =>
      (r.code &&
        say(`ai.report.summary.${summaryCode(r)}`, {
          problems: String(r.problems),
          warnings: String(r.warnings),
        })) ||
      r.summary,
    name: (f: Finding) => say(`ai.report.what.${f.what}`, f.params) ?? f.name,
    detail: (f: Finding) => {
      const facts = (f.facts ?? []).map((x) => say(`ai.report.fact.${x.code}`, x.params));
      return facts.length > 0 && facts.every((x) => x !== null)
        ? facts.join(" ")
        : (f.detail ?? "");
    },
  };
}

function ReportCard({ report }: { report: Report }) {
  const intl = useIntl();
  const words = useReportWords();
  return (
    <div className={frame}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="font-medium">{words.title(report)}</span>
        <Badge variant={reportTone[report.status]}>
          {intl.formatMessage(m("ai.report.status"), { status: report.status })}
        </Badge>
      </div>
      <p className="text-muted-foreground">{words.summary(report)}</p>
      <ul className="flex flex-col gap-2">
        {(report.findings ?? []).map((f) => {
          const detail = words.detail(f);
          return (
            // What a finding is about tells it apart, as two findings can
            // have the same English.
            <li
              key={`${f.what}:${JSON.stringify(f.params ?? {})}:${f.name}:${f.evidence ?? ""}:${f.detail ?? ""}`}
              className="flex flex-col gap-0.5"
            >
              <StatusDot
                status={findingStatus[f.status]}
                label={intl.formatMessage(m("ai.finding"), {
                  name: words.name(f),
                  status: f.status,
                })}
              />
              {detail ? <p className="ps-4 text-muted-foreground">{detail}</p> : null}
              {f.link ? (
                <span className="ps-4">
                  <PanelLink to={f.link}>{intl.formatMessage(m("ai.card.evidence"))}</PanelLink>
                </span>
              ) : null}
            </li>
          );
        })}
      </ul>
    </div>
  );
}

function ApprovalCard({ card, actions }: { card: Card; actions: CardActions }) {
  const intl = useIntl();
  const data = (card.data ?? {}) as {
    command?: string;
    reason?: string;
    risk?: string;
    arguments?: unknown;
  };
  const shell = typeof data.command === "string";
  return (
    <div className={frame}>
      <div className="flex flex-wrap items-center gap-2">
        <ShieldAlert className="size-4 text-warning" aria-hidden="true" />
        <span className="font-medium">
          {shell ? intl.formatMessage(m("ai.card.shell")) : card.title}
        </span>
        {data.risk ? (
          <Badge variant={data.risk === "high" || data.risk === "critical" ? "danger" : "warning"}>
            {intl.formatMessage(m("ai.risk"), { risk: data.risk })}
          </Badge>
        ) : null}
      </div>
      {shell ? (
        <>
          {data.reason ? (
            <p className="whitespace-pre-wrap break-words">
              <span className="text-muted-foreground">
                {intl.formatMessage(m("ai.card.shellReason"))}
              </span>{" "}
              {data.reason}
            </p>
          ) : null}
          <pre className="overflow-x-auto rounded bg-muted p-2 font-mono text-xs">
            {data.command}
          </pre>
        </>
      ) : data.arguments !== undefined ? (
        <details>
          <summary className="cursor-pointer text-muted-foreground">
            {intl.formatMessage(m("ai.card.arguments"))}
          </summary>
          <pre className="mt-1 overflow-x-auto rounded bg-muted p-2 font-mono text-xs">
            {JSON.stringify(data.arguments, null, 2)}
          </pre>
        </details>
      ) : null}
      {actions.waiting ? (
        <div className="flex flex-wrap gap-2">
          <Button size="sm" onClick={actions.onApprove} busy={actions.busy}>
            {intl.formatMessage(shell ? m("ai.approve.shell") : m("ai.approve"))}
          </Button>
          <Button size="sm" variant="outline" onClick={actions.onDeny} disabled={actions.busy}>
            {intl.formatMessage(m("ai.deny"))}
          </Button>
        </div>
      ) : null}
      {shell && actions.waiting ? (
        <p className="text-muted-foreground text-xs">
          {intl.formatMessage(m("ai.approve.shellNote"))}
        </p>
      ) : null}
    </div>
  );
}

/** A log excerpt, whose lines can be picked one at a time to have the assistant explain it. */
function LogCard({ card, onExplain }: { card: Card; onExplain: (line: string) => void }) {
  const intl = useIntl();
  const [picked, setPicked] = useState<number | null>(null);
  const lines = Array.isArray(card.data) ? (card.data as unknown[]).map(String) : [];
  const line = picked === null ? "" : (lines[picked] ?? "").trim();
  return (
    <div className={frame}>
      <div className="flex items-center gap-2">
        <ScrollText className="size-4 text-muted-foreground" aria-hidden="true" />
        <span className="font-medium">{card.title}</span>
      </div>
      {lines.length > 0 ? (
        <div className="max-h-48 overflow-auto rounded bg-muted p-1 font-mono text-xs leading-snug">
          {lines.map((text, i) => (
            <button
              // biome-ignore lint/suspicious/noArrayIndexKey: a log repeats lines, so only their place tells them apart
              key={i}
              type="button"
              aria-pressed={picked === i}
              onClick={() => setPicked(picked === i ? null : i)}
              className={cn(
                "block w-full whitespace-pre-wrap break-all rounded px-1 text-start hover:bg-accent",
                picked === i && "bg-accent text-accent-foreground",
              )}
            >
              {text || " "}
            </button>
          ))}
        </div>
      ) : (
        <p className="text-muted-foreground">{intl.formatMessage(m("ai.card.noLines"))}</p>
      )}
      {line ? (
        <Button size="sm" variant="outline" className="self-start" onClick={() => onExplain(line)}>
          <Sparkles className="size-4" aria-hidden="true" />
          {intl.formatMessage(m("ai.card.explainLine"))}
        </Button>
      ) : lines.length > 0 ? (
        <p className="text-muted-foreground text-xs">{intl.formatMessage(m("ai.card.pickLine"))}</p>
      ) : null}
    </div>
  );
}

/** What the panel shows with a message: change sets, approvals, reports, logs, charts and evidence. */
export function MessageCard({ card, actions }: { card: Card; actions: CardActions }) {
  const intl = useIntl();
  switch (card.type) {
    case "changeset":
      return (
        <div className={frame}>
          <div className="flex items-center gap-2">
            <Undo2 className="size-4 text-muted-foreground" aria-hidden="true" />
            <span className="font-medium">{card.title}</span>
          </div>
          {card.id ? (
            <PanelLink to={`/changes/${encodeURIComponent(card.id)}`}>
              {intl.formatMessage(m("ai.card.review"))}
            </PanelLink>
          ) : null}
        </div>
      );
    case "approval":
      return <ApprovalCard card={card} actions={actions} />;
    case "report":
      return card.data ? <ReportCard report={card.data as Report} /> : null;
    case "log":
      return <LogCard card={card} onExplain={actions.onExplain} />;
    case "chart":
      return (
        <Suspense fallback={<Skeleton className="h-20 w-full" />}>
          <ChartCard card={card} />
        </Suspense>
      );
    case "evidence":
      return card.link ? (
        <div className="flex items-center gap-2 text-sm">
          <FileSearch className="size-4 text-muted-foreground" aria-hidden="true" />
          <PanelLink to={card.link}>
            {intl.formatMessage(m("ai.card.source"), { title: card.title ?? card.id ?? "" })}
          </PanelLink>
        </div>
      ) : null;
    default:
      return null;
  }
}
