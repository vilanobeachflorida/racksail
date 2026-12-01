import { Link } from "@tanstack/react-router";
import { ArrowRight, Lightbulb } from "lucide-react";
import { type ReactNode, useCallback, useState } from "react";
import { type IntlShape, useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { type ChangeRequest, useChangeFlow } from "@/app/screens/changes/flow";
import { useKindLabels } from "@/app/screens/resources/labels";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Badge } from "@/design/components/ui/display";
import { type Status, StatusDot } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { messageArguments } from "@/lib/events";
import { type Formatters, useFormat } from "@/lib/format";
import {
  applySuggestion,
  type ComparisonSpec,
  type Evidence,
  type Findings,
  type RequestDigest,
  type Suggestion,
} from "./api";
import { m } from "./m";

export { m };

/**
 * Takes a change the module builds through its preview and applying it,
 * in the panel's change dialog: start opens the dialog on the preview.
 */
export function useChange(options: { onApplied?: (applied: ChangeSet) => void } = {}): {
  start: (title: string, description: string | undefined, request: ChangeRequest) => void;
  dialog: ReactNode;
} {
  const labels = useKindLabels();
  const flow = useChangeFlow(options.onApplied ? { onApplied: options.onApplied } : {});
  const [open, setOpen] = useState(false);
  const [what, setWhat] = useState<{ title: string; description?: string } | null>(null);
  const start = useCallback(
    (title: string, description: string | undefined, request: ChangeRequest) => {
      setWhat(description ? { title, description } : { title });
      setOpen(true);
      // What kept the change from planning shows in the dialog.
      flow.preview(request).catch(() => {});
    },
    [flow],
  );
  const dialog = what ? (
    <ChangeDialog
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        if (!next) {
          setWhat(null);
        }
      }}
      title={what.title}
      {...(what.description ? { description: what.description } : {})}
      flow={flow}
      kindLabel={labels.kind}
      resourceName={labels.resourceName}
    />
  ) : null;
  return { start, dialog };
}

/** A message of the module's catalogs when it has one, or the English the server gave. */
export function messageOr(
  intl: IntlShape,
  id: string,
  english: string,
  values?: Record<string, string | number>,
): string {
  return Object.hasOwn(intl.messages, id) ? intl.formatMessage({ id }, values) : english;
}

/** A measurement's name, such as "95th percentile response time". */
export function metricName(intl: IntlShape, metric: string): string {
  return messageOr(intl, `performance.metric.${metric}`, metric);
}

/** A time in milliseconds, in milliseconds below a second and in seconds above. */
export function formatMs(intl: IntlShape, ms: number): string {
  return ms < 1000
    ? intl.formatNumber(ms, {
        style: "unit",
        unit: "millisecond",
        unitDisplay: "short",
        maximumFractionDigits: 0,
      })
    : intl.formatNumber(ms / 1000, {
        style: "unit",
        unit: "second",
        unitDisplay: "short",
        maximumFractionDigits: ms < 10_000 ? 2 : 1,
      });
}

/** A measurement's value in its unit. */
export function formatMetric(
  intl: IntlShape,
  format: Formatters,
  unit: string,
  value: number,
): string {
  switch (unit) {
    case "ms":
      return formatMs(intl, value);
    case "percent":
      return format.percent(value / 100, 1);
    case "mb":
      return format.bytes(value * 1024 * 1024, { binary: true });
    case "rpm":
      return intl.formatMessage(m("performance.unit.rpm"), {
        value: format.number(value, { maximumFractionDigits: 1 }),
      });
    case "qps":
      return intl.formatMessage(m("performance.unit.qps"), {
        value: format.number(value, { maximumFractionDigits: 1 }),
      });
    default:
      return format.number(value, { maximumFractionDigits: 1 });
  }
}

const numeric = /^-?\d+(\.\d+)?$/;

/** Values the server sends as text, numbers as numbers so messages count and format them for the locale. */
function valuesOf(params?: Record<string, string>): Record<string, string | number> {
  const out: Record<string, string | number> = {};
  for (const [key, value] of Object.entries(params ?? {})) {
    out[key] = numeric.test(value) ? Number(value) : value;
  }
  return out;
}

/** A suggestion's values. */
function paramsOf(s: Suggestion): Record<string, string | number> {
  return valuesOf(s.params);
}

/** A message of the module's catalogs when it has one and every value it names, or the English the server gave. */
function complete(
  intl: IntlShape,
  id: string,
  english: string,
  values: Record<string, string | number>,
): string {
  const text = intl.messages[id];
  return typeof text === "string" && messageArguments(text).every((name) => name in values)
    ? intl.formatMessage({ id }, values)
    : english;
}

/**
 * What a comparison's change was, in the person's language: an app preset
 * or a one-click cache by its site, a suggestion by its rule's words with
 * the values it found, and a change a person made by the words they gave.
 */
export function comparisonTitle(intl: IntlShape, spec: ComparisonSpec): string {
  const values = valuesOf(spec.params);
  const site = spec.params?.site;
  const app = spec.params?.app;
  if (spec.source === "preset" && site && app) {
    return complete(intl, "performance.comparison.title.preset", spec.title, {
      site,
      app: messageOr(intl, `performance.kinds.preset.values.app.${app}`, app),
    });
  }
  if (spec.source === "one-click" && site && spec.rule === "page-cache") {
    return complete(intl, "performance.comparison.title.pageCache", spec.title, { site });
  }
  if (spec.source === "one-click" && site && spec.rule === "object-cache") {
    return complete(intl, "performance.comparison.title.objectCache", spec.title, { site });
  }
  if (spec.rule && spec.source !== "manual") {
    return complete(intl, `performance.rule.${spec.rule}`, spec.title, values);
  }
  return spec.title;
}

/** What a suggestion says, in the person's language: its rule's words with the values it found. */
export function suggestionTitle(intl: IntlShape, s: Suggestion): string {
  return messageOr(intl, `performance.rule.${s.rule}`, s.title, paramsOf(s));
}

/** What applying a suggestion is expected to do. */
export function suggestionImpact(intl: IntlShape, s: Suggestion): string {
  return messageOr(intl, `performance.rule.${s.rule}.impact`, s.impact.text, paramsOf(s));
}

/** How much a suggestion matters, as a badge. */
export function SeverityBadge({ severity }: { severity: Suggestion["severity"] }) {
  const intl = useIntl();
  const variant = severity === "high" ? "warning" : severity === "medium" ? "info" : "neutral";
  return (
    <Badge variant={variant}>{intl.formatMessage(m("performance.severity"), { severity })}</Badge>
  );
}

/** How a change compares, as a badge. */
export function VerdictBadge({ verdict, rolledBack }: { verdict?: string; rolledBack?: boolean }) {
  const intl = useIntl();
  if (rolledBack) {
    return (
      <Badge variant="neutral">{intl.formatMessage(m("performance.verdict.rolledBack"))}</Badge>
    );
  }
  const variant =
    verdict === "better"
      ? "success"
      : verdict === "worse"
        ? "danger"
        : verdict === "measuring"
          ? "info"
          : "neutral";
  return (
    <Badge variant={variant}>
      {intl.formatMessage(m("performance.verdict"), { verdict: verdict || "measuring" })}
    </Badge>
  );
}

/** The measurements a suggestion rests on. */
function EvidenceList({ evidence }: { evidence: readonly Evidence[] }) {
  const intl = useIntl();
  const format = useFormat();
  if (evidence.length === 0) {
    return null;
  }
  return (
    <dl className="grid gap-x-4 gap-y-1 text-sm sm:grid-cols-[auto_1fr]">
      {evidence.map((e) => (
        <div key={e.metric} className="contents">
          <dt className="text-muted-foreground">{metricName(intl, e.metric)}</dt>
          <dd>
            {intl.formatMessage(m("performance.evidence.value"), {
              value: formatMetric(intl, format, e.unit, e.value),
              limit: e.threshold ? "yes" : "no",
              threshold: e.threshold ? formatMetric(intl, format, e.unit, e.threshold) : "",
              window: e.window,
            })}
          </dd>
        </div>
      ))}
    </dl>
  );
}

/**
 * One suggestion: what it is, what it rests on and what to expect, and
 * applying it in the change dialog, which previews it first.
 */
export function SuggestionCard({
  suggestion: s,
  showTarget,
}: {
  suggestion: Suggestion;
  showTarget?: boolean;
}) {
  const intl = useIntl();
  const format = useFormat();
  const api = useApi();
  const allowed = usePermission();
  const change = useChange();
  const title = suggestionTitle(intl, s);
  const titleId = `suggestion-${s.id}`;
  return (
    <Card aria-labelledby={titleId}>
      <CardHeader>
        <div className="flex flex-wrap items-start justify-between gap-2">
          <CardTitle id={titleId} className="flex items-start gap-2 text-base">
            <Lightbulb
              className="mt-0.5 size-4 shrink-0 text-muted-foreground"
              aria-hidden="true"
            />
            {title}
          </CardTitle>
          <SeverityBadge severity={s.severity} />
        </div>
        {showTarget ? (
          <CardDescription>
            <Link to={targetPath(s.targetKind, s.target)} className="hover:underline">
              {intl.formatMessage(m("performance.suggestion.for"), { target: s.targetName })}
            </Link>
          </CardDescription>
        ) : null}
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        <EvidenceList evidence={s.evidence ?? []} />
        <p className="flex items-start gap-2 text-sm">
          <ArrowRight
            className="mt-0.5 size-4 shrink-0 text-muted-foreground rtl:-scale-x-100"
            aria-hidden="true"
          />
          {suggestionImpact(intl, s)}
        </p>
        {s.changes?.length ? (
          <ul className="flex flex-col gap-1 text-muted-foreground text-xs">
            {s.changes.map((c) => (
              <li key={c.path}>
                <code translate="no" className="font-mono">
                  {intl.formatMessage(m("performance.suggestion.change"), {
                    path: c.path,
                    before: c.before === undefined ? format.none : JSON.stringify(c.before),
                    after: c.after === undefined ? format.none : JSON.stringify(c.after),
                  })}
                </code>
              </li>
            ))}
          </ul>
        ) : null}
        {(s.changes?.length || s.create) && allowed("performance.comparison.create") ? (
          <div className="flex flex-wrap items-center justify-between gap-2">
            <p className="text-muted-foreground text-xs">
              {intl.formatMessage(m("performance.suggestion.measured"))}
            </p>
            <Button
              aria-haspopup="dialog"
              size="sm"
              variant="outline"
              onClick={() =>
                change.start(
                  title,
                  intl.formatMessage(m("performance.suggestion.applyDescription")),
                  { send: (options) => applySuggestion(api, s.id, options) },
                )
              }
            >
              {intl.formatMessage(m("performance.suggestion.apply"))}
            </Button>
          </div>
        ) : null}
      </CardContent>
      {change.dialog}
    </Card>
  );
}

/** How the latest measurement of a site or a database server went, and when. */
export function FindingsState({ findings }: { findings: Findings }) {
  const intl = useIntl();
  const format = useFormat();
  const at = findings.at && !findings.at.startsWith("0001-") ? new Date(findings.at) : undefined;
  if (!findings.state || !at) {
    return (
      <StatusDot status="unknown" label={intl.formatMessage(m("performance.findings.never"))} />
    );
  }
  const status: Status =
    findings.state === "measured"
      ? "ok"
      : findings.state === "failed"
        ? "error"
        : findings.state === "stopped"
          ? "off"
          : "warning";
  return (
    <div className="flex flex-col gap-1">
      <StatusDot
        status={status}
        label={intl.formatMessage(m("performance.findings.state"), {
          state: findings.state,
          when: format.relative(at),
        })}
      />
      {findings.state === "failed" && findings.error ? (
        <p className="text-muted-foreground text-sm">{findings.error}</p>
      ) : null}
    </div>
  );
}

/** Where a site's or a database server's own screen is. */
export function targetPath(kind: string, id: string): string {
  const base = kind === "databases.server" ? "/databases/servers/" : "/web/sites/";
  return base + encodeURIComponent(id);
}

/** The slowest pages of a site, slowest in all first. */
export function SlowRequests({ digests }: { digests: readonly RequestDigest[] }) {
  const intl = useIntl();
  const format = useFormat();
  return (
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead>{intl.formatMessage(m("performance.slow.page"))}</TableHead>
          <TableHead className="text-end">
            {intl.formatMessage(m("performance.slow.count"))}
          </TableHead>
          <TableHead className="text-end">
            {intl.formatMessage(m("performance.slow.average"))}
          </TableHead>
          <TableHead className="text-end">
            {intl.formatMessage(m("performance.slow.slowest"))}
          </TableHead>
          <TableHead className="text-end">
            {intl.formatMessage(m("performance.slow.memory"))}
          </TableHead>
          <TableHead>{intl.formatMessage(m("performance.slow.lastSeen"))}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {digests.map((d) => (
          <TableRow key={`${d.method} ${d.path}`}>
            <TableCell>
              <code translate="no" className="break-all font-mono text-xs">
                {d.method} {d.path}
              </code>
            </TableCell>
            <TableCell className="text-end tabular-nums">{format.number(d.count)}</TableCell>
            <TableCell className="text-end tabular-nums">
              {formatMs(intl, d.count > 0 ? d.totalMs / d.count : 0)}
            </TableCell>
            <TableCell className="text-end tabular-nums">{formatMs(intl, d.maxMs)}</TableCell>
            <TableCell className="text-end tabular-nums">
              {d.memoryMB
                ? format.bytes(d.memoryMB * 1024 * 1024, { binary: true })
                : intl.formatMessage(m("performance.slow.memoryUnknown"))}
            </TableCell>
            <TableCell>{format.relative(new Date(d.lastSeen))}</TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}
