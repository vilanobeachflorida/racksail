import { Link, useSearch } from "@tanstack/react-router";
import { Lightbulb } from "lucide-react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { paths, type Suggestion, useSuggestions, useTarget } from "./api";
import { PerformanceMessages } from "./catalog";
import { FindingsState, m, SuggestionCard, targetPath } from "./parts";

const severities = ["high", "medium", "low", "info"] as const;
type Severity = (typeof severities)[number];

function isSeverity(value: unknown): value is Severity {
  return typeof value === "string" && (severities as readonly string[]).includes(value);
}

/**
 * Everything the rules suggest now, the most pressing first, or what they
 * suggest for one site or database server when the address names it.
 */
function Suggestions() {
  const intl = useIntl();
  const search = useSearch({ strict: false }) as { target?: unknown; severity?: unknown };
  const target = typeof search.target === "string" && search.target ? search.target : undefined;
  const severity = isSeverity(search.severity) ? search.severity : undefined;
  const suggestions = useSuggestions(target ? { target } : {});
  const list = suggestions.data ?? [];
  const shown = severity ? list.filter((s) => s.severity === severity) : list;
  return (
    <div className="mx-auto flex max-w-4xl flex-col gap-6">
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">
          {intl.formatMessage(m("performance.suggestions.title"))}
        </h1>
        <p className="text-muted-foreground">
          {intl.formatMessage(m("performance.suggestions.description"))}
        </p>
      </header>
      {target ? <TargetFilter id={target} /> : null}
      <nav
        aria-label={intl.formatMessage(m("performance.suggestions.filter"))}
        className="flex flex-wrap gap-2"
      >
        <SeverityLink current={severity} target={target} list={list} />
        {severities.map((s) => (
          <SeverityLink key={s} severity={s} current={severity} target={target} list={list} />
        ))}
      </nav>
      {suggestions.isPending ? (
        <Skeleton className="h-64 w-full" />
      ) : suggestions.isError ? (
        <ErrorState
          title={intl.formatMessage(m("performance.suggestions.loadFailed"))}
          error={suggestions.error}
          onRetry={() => void suggestions.refetch()}
        />
      ) : shown.length === 0 ? (
        <EmptyState
          icon={Lightbulb}
          title={intl.formatMessage(m("performance.suggestions.none"))}
          description={intl.formatMessage(m("performance.suggestions.noneHelp"))}
        />
      ) : (
        <ul className="flex flex-col gap-3">
          {shown.map((s) => (
            <li key={s.id}>
              <SuggestionCard suggestion={s} showTarget={!target} />
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

/** The one site or server the list is of, how its latest measurement went, and the way back to all. */
function TargetFilter({ id }: { id: string }) {
  const intl = useIntl();
  const target = useTarget(id, 1);
  if (target.isPending) {
    return <Skeleton className="h-10 w-full" />;
  }
  if (target.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("performance.target.loadFailed"))}
        error={target.error}
        onRetry={() => void target.refetch()}
      />
    );
  }
  const t = target.data;
  return (
    <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-border p-3">
      <div className="flex min-w-0 flex-col gap-1">
        <p className="text-sm">
          {intl.formatMessage(m("performance.suggestions.for"), {
            name: (
              <Link
                key="name"
                to={targetPath(t.kind, t.target)}
                className="font-medium hover:underline"
              >
                <span translate="no">{t.name}</span>
              </Link>
            ),
          })}
        </p>
        <FindingsState findings={t.findings} />
      </div>
      <Button asChild variant="outline" size="sm">
        <Link to={paths.suggestions}>{intl.formatMessage(m("performance.suggestions.all"))}</Link>
      </Button>
    </div>
  );
}

/** A link that shows the suggestions of one severity, or of every one. */
function SeverityLink({
  severity,
  current,
  target,
  list,
}: {
  severity?: Severity;
  current: Severity | undefined;
  target: string | undefined;
  list: readonly Suggestion[];
}) {
  const intl = useIntl();
  const count = severity ? list.filter((s) => s.severity === severity).length : list.length;
  const selected = severity === current;
  return (
    <Button asChild variant={selected ? "secondary" : "ghost"} size="sm">
      <Link
        to={paths.suggestions}
        search={{ ...(target ? { target } : {}), ...(severity ? { severity } : {}) }}
        aria-current={selected ? "page" : undefined}
      >
        {severity
          ? intl.formatMessage(m("performance.suggestions.severity"), { severity, count })
          : intl.formatMessage(m("performance.suggestions.every"), { count })}
      </Link>
    </Button>
  );
}

export default function PerformanceSuggestions() {
  return (
    <PerformanceMessages>
      <Suggestions />
    </PerformanceMessages>
  );
}
