import { FileText, Pause, Play, Trash2 } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import { EmptyState, StatusDot } from "@/design/components/ui/states";
import { ApiError, isProblem } from "@/lib/api/client";
import { errorMessage } from "@/lib/errors";
import { useLiveEvents } from "@/lib/live";
import type { ResourceContext } from "@/modules/types";
import { logStreamURL, workloadOf } from "./api";
import { messages as m } from "./messages";
import type { LogLine, StackStatus } from "./model";
import { ChoiceField } from "./select-fields";

/** How many lines the tab keeps; older ones scroll away. */
export const keptLines = 2000;

/** A line as the tab keeps it, numbered in the order it came. */
export interface KeptLine extends LogLine {
  seq: number;
}

/** Lines added to what was kept, numbered on from it, the oldest dropped beyond keptLines. */
export function appendLines(kept: readonly KeptLine[], more: readonly LogLine[]): KeptLine[] {
  const next = (kept[kept.length - 1]?.seq ?? 0) + 1;
  const all = [...kept, ...more.map((l, i) => ({ ...l, seq: next + i }))];
  return all.length > keptLines ? all.slice(all.length - keptLines) : all;
}

/**
 * The output of an app's container, or a stack's, as it comes: the last
 * lines first, then each new one, which the panel streams. It can be
 * paused while reading, filtered, and narrowed to one of a stack's
 * services.
 */
export default function LogsTab({ kind, resource }: ResourceContext) {
  const intl = useIntl();
  const workload = workloadOf(kind);
  const services =
    workload === "stacks"
      ? ((resource.status as StackStatus | null)?.services ?? []).map((s) => s.name)
      : [];
  const [service, setService] = useState("");
  const [filter, setFilter] = useState("");
  const [paused, setPaused] = useState(false);
  const [lines, setLines] = useState<KeptLine[]>([]);
  const [waiting, setWaiting] = useState<KeptLine[]>([]);
  const [problem, setProblem] = useState<unknown>(null);
  const pausedRef = useRef(paused);
  useEffect(() => {
    pausedRef.current = paused;
  });
  const box = useRef<HTMLDivElement>(null);
  // Whether the view follows new lines, which it stops doing once the
  // person scrolls up to read.
  const follow = useRef(true);
  const status = useLiveEvents<unknown>(
    logStreamURL(workload, resource.id, service, 200),
    ["lines", "problem"],
    (event) => {
      if (event.type === "problem") {
        setProblem(
          isProblem(event.data)
            ? new ApiError(event.data.status ?? 500, event.data)
            : new Error(String(event.data)),
        );
        return;
      }
      setProblem(null);
      const more = ((event.data as { lines?: LogLine[] | null }).lines ?? []).filter(Boolean);
      if (pausedRef.current) {
        setWaiting((w) => appendLines(w, more));
      } else {
        setLines((l) => appendLines(l, more));
      }
    },
    // A stream that connects again starts with the last lines, so what was
    // kept goes; one waiting for a connection sends nothing yet, so the
    // lines stay until it connects.
    (reason) => {
      if (reason !== "waiting") {
        setLines([]);
        setWaiting([]);
      }
    },
  );
  const count = lines.length;
  useEffect(() => {
    const el = box.current;
    if (el && follow.current && count > 0) {
      el.scrollTop = el.scrollHeight;
    }
  }, [count]);
  const needle = filter.trim().toLowerCase();
  const shown = needle ? lines.filter((l) => l.text.toLowerCase().includes(needle)) : lines;
  const choose = (next: string) => {
    setService(next === "*" ? "" : next);
    setLines([]);
    setWaiting([]);
  };
  const name = String((resource.spec as { name?: string } | null)?.name ?? resource.id);
  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-end gap-3">
        {services.length > 0 ? (
          <ChoiceField
            label={intl.formatMessage(m.logsService)}
            value={service || "*"}
            values={["*", ...services]}
            onChange={choose}
            name={(s) => (s === "*" ? intl.formatMessage(m.logsAll) : s)}
          />
        ) : null}
        <Field label={intl.formatMessage(m.logsFilter)} className="min-w-48 flex-1">
          <Input type="search" value={filter} onChange={(e) => setFilter(e.target.value)} />
        </Field>
        <StatusDot
          status={status === "open" ? "ok" : status === "retrying" ? "warning" : "pending"}
          label={intl.formatMessage(m.logsStatus, { status })}
          className="h-control-md"
        />
        <Button
          type="button"
          variant="outline"
          onClick={() => {
            if (paused) {
              setLines((l) => appendLines(l, waiting));
              setWaiting([]);
            }
            setPaused(!paused);
          }}
        >
          {paused ? <Play aria-hidden="true" /> : <Pause aria-hidden="true" />}
          {intl.formatMessage(paused ? m.logsResume : m.logsPause)}
        </Button>
        <Button
          type="button"
          variant="ghost"
          onClick={() => {
            setLines([]);
            setWaiting([]);
          }}
        >
          <Trash2 aria-hidden="true" />
          {intl.formatMessage(m.logsClear)}
        </Button>
      </div>
      {problem ? (
        <Alert tone="danger" title={intl.formatMessage(m.logsFailed)}>
          {errorMessage(intl, problem)}
        </Alert>
      ) : null}
      {paused && waiting.length > 0 ? (
        <p className="text-muted-foreground text-sm" aria-live="polite">
          {intl.formatMessage(m.logsWaiting, { count: waiting.length })}
        </p>
      ) : null}
      {lines.length === 0 ? (
        <EmptyState
          icon={FileText}
          title={intl.formatMessage(m.logsEmpty)}
          description={intl.formatMessage(m.logsEmptyHelp)}
        />
      ) : (
        <div
          ref={box}
          role="log"
          aria-live="off"
          aria-label={intl.formatMessage(m.logsLabel, { name })}
          // The log scrolls, so it takes focus for the keyboard to scroll it.
          // biome-ignore lint/a11y/noNoninteractiveTabindex: a scrolling log needs focus to scroll by keyboard
          tabIndex={0}
          onScroll={(e) => {
            const el = e.currentTarget;
            follow.current = el.scrollHeight - el.scrollTop - el.clientHeight < 40;
          }}
          className="h-96 overflow-auto rounded-md border border-border bg-surface-sunken p-3 font-mono text-xs leading-relaxed focus-visible:focus-ring"
          translate="no"
        >
          {shown.length === 0 ? (
            <p className="text-muted-foreground">{intl.formatMessage(m.logsNoMatch, { filter })}</p>
          ) : (
            shown.map((l) => (
              <div key={l.seq} className="whitespace-pre-wrap break-all">
                <time dateTime={l.time} className="me-2 text-muted-foreground">
                  {intl.formatTime(new Date(l.time), {
                    hour: "2-digit",
                    minute: "2-digit",
                    second: "2-digit",
                  })}
                </time>
                {l.service && !service ? (
                  <span className="me-2 text-muted-foreground">{l.service}</span>
                ) : null}
                <span className={l.stream === "stderr" ? "text-danger" : undefined}>{l.text}</span>
              </div>
            ))
          )}
        </div>
      )}
    </div>
  );
}
