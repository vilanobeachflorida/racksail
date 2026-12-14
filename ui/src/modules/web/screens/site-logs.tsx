import { Pause, Play } from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Input } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { useLiveEvents } from "@/lib/live";
import { cn } from "@/lib/utils";
import { type LogLine, type LogSource, type Site, useSiteLogs } from "../api";
import { m } from "../messages";

/** How many lines the screen keeps while following a log. */
const keep = 2000;

/** One line, with what an access log line says set apart. */
function Line({ line }: { line: LogLine }) {
  const a = line.access;
  return (
    // A log's lines are what the site and the edge wrote, not for translating.
    <div
      translate="no"
      className={cn(
        "whitespace-pre-wrap break-all",
        line.level === "error"
          ? "text-danger"
          : line.level === "warning"
            ? "text-warning"
            : undefined,
      )}
    >
      {line.time ? <span className="text-muted-foreground">{line.time.slice(11, 19)} </span> : null}
      {a
        ? `${a.method} ${a.host}${a.path} ${a.status} ${a.durationMs}ms ${a.ip}${a.page ? ` ${a.page}` : ""}`
        : line.message}
    </div>
  );
}

/** The site's logs: its application, PHP, the edge's access log and deploys, followed as they grow. */
export function Logs({ site }: { site: Site }) {
  const intl = useIntl();
  const php = site.spec.stack === "php" || site.spec.stack === "apache";
  const [source, setSource] = useState<LogSource>(site.spec.stack === "static" ? "access" : "app");
  const [grep, setGrep] = useState("");
  const [typed, setTyped] = useState("");
  const [following, setFollowing] = useState(false);
  const [followed, setFollowed] = useState<LogLine[]>([]);
  const logs = useSiteLogs(site.id, source, grep);
  const box = useRef<HTMLDivElement>(null);

  useEffect(() => {
    const t = setTimeout(() => setGrep(typed.trim()), 300);
    return () => clearTimeout(t);
  }, [typed]);

  // What was followed belongs to one log, filtered one way.
  // biome-ignore lint/correctness/useExhaustiveDependencies: a new log or filter starts over
  useEffect(() => setFollowed([]), [following, source, grep, site.id]);
  const params = new URLSearchParams({ source, ...(grep ? { grep } : {}) });
  useLiveEvents<LogLine>(
    following ? `/api/v1/web/sites/${encodeURIComponent(site.id)}/logs/stream?${params}` : null,
    ["line"],
    (event) => setFollowed((lines) => [...lines, event.data].slice(-keep)),
    // Lines may have been missed while the stream was away: read the log again.
    () => {
      setFollowed([]);
      void logs.refetch();
    },
  );

  // Lines are told apart by where they are in what was read, since a log
  // can say the same thing twice in the same second.
  const lines = useMemo(
    () =>
      [...(logs.data?.lines ?? []), ...followed]
        .slice(-keep)
        .map((line, n) => ({ id: `${n}:${line.cursor ?? line.time ?? ""}`, line })),
    [logs.data, followed],
  );

  useEffect(() => {
    if (following && box.current && lines.length > 0) {
      box.current.scrollTop = box.current.scrollHeight;
    }
  }, [following, lines.length]);

  const sources: LogSource[] = php
    ? ["app", "php", "access", "deploy"]
    : ["app", "access", "deploy"];
  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center gap-2">
        <Select value={source} onValueChange={(v) => setSource(v as LogSource)}>
          <SelectTrigger className="w-48" aria-label={intl.formatMessage(m("web.logs.source"))}>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {sources.map((s) => (
              <SelectItem key={s} value={s}>
                {intl.formatMessage(m("web.logs.sourceName"), { source: s })}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <Input
          type="search"
          className="w-64"
          value={typed}
          onChange={(e) => setTyped(e.target.value)}
          placeholder={intl.formatMessage(m("web.logs.filter"))}
          aria-label={intl.formatMessage(m("web.logs.filter"))}
        />
        <Button variant="outline" onClick={() => setFollowing((f) => !f)} aria-pressed={following}>
          {following ? <Pause aria-hidden="true" /> : <Play aria-hidden="true" />}
          {intl.formatMessage(following ? m("web.logs.stop") : m("web.logs.follow"))}
        </Button>
      </div>
      {logs.isPending ? (
        <Skeleton className="h-96 w-full" />
      ) : logs.isError ? (
        <ErrorState
          title={intl.formatMessage(m("web.logs.failed"))}
          error={logs.error}
          onRetry={() => void logs.refetch()}
        />
      ) : (
        <div
          ref={box}
          role="log"
          aria-live={following ? "polite" : "off"}
          aria-label={intl.formatMessage(m("web.logs.label"), { source })}
          className="h-[28rem] overflow-auto rounded-lg border border-border bg-muted p-3 font-mono text-xs"
        >
          {lines.length === 0 ? (
            <p className="text-muted-foreground">{intl.formatMessage(m("web.logs.empty"))}</p>
          ) : (
            lines.map((l) => <Line key={l.id} line={l.line} />)
          )}
        </div>
      )}
    </div>
  );
}
