import { FileDiff } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { useFormat } from "@/lib/format";
import { cn } from "@/lib/utils";
import { type Diff, useDiff, useVersions } from "../api";
import { ListSkeleton, m } from "../parts";

/**
 * How a file differs from one of its snapshots, the latest unless the
 * person picks another; the editor shows it beside the file (editor.tsx).
 */
export default function ComparePanel({ account, path }: { account: string; path: string }) {
  const intl = useIntl();
  const format = useFormat();
  const [version, setVersion] = useState("");
  const versions = useVersions(account, path);
  const diff = useDiff(account, path, version, true);
  return (
    <section
      className="flex min-w-0 flex-col gap-3"
      aria-label={intl.formatMessage(m("files.diff.title"))}
    >
      {versions.isPending ? (
        <ListSkeleton rows={4} />
      ) : (versions.data ?? []).length === 0 ? (
        <EmptyState
          icon={FileDiff}
          title={intl.formatMessage(m("files.diff.noSnapshots"))}
          description={intl.formatMessage(m("files.diff.noSnapshotsHelp"))}
        />
      ) : (
        <>
          <Select value={version || (versions.data?.[0]?.id ?? "")} onValueChange={setVersion}>
            <SelectTrigger aria-label={intl.formatMessage(m("files.diff.snapshot"))}>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {(versions.data ?? []).map((v) => (
                <SelectItem key={v.id} value={v.id}>
                  {intl.formatMessage(m("files.diff.taken"), {
                    when: format.dateTime(new Date(v.taken)),
                    size: format.bytes(v.size, { binary: true }),
                  })}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          {diff.isPending ? (
            <ListSkeleton rows={6} />
          ) : diff.isError ? (
            <ErrorState
              title={intl.formatMessage(m("files.diff.failed"))}
              error={diff.error}
              onRetry={() => void diff.refetch()}
            />
          ) : (
            <DiffView diff={diff.data} />
          )}
        </>
      )}
    </section>
  );
}

/** How a file differs from a snapshot of it, stretch by stretch. */
export function DiffView({ diff }: { diff: Diff }) {
  const intl = useIntl();
  if (diff.same) {
    return <p className="text-sm">{intl.formatMessage(m("files.diff.same"))}</p>;
  }
  if (diff.binary || diff.large) {
    return (
      <p className="text-sm">
        {intl.formatMessage(diff.binary ? m("files.diff.binary") : m("files.diff.large"))}
      </p>
    );
  }
  return (
    <div className="flex flex-col gap-3">
      <p className="text-sm">
        {intl.formatMessage(diff.gone ? m("files.diff.gone") : m("files.diff.summary"), {
          added: diff.added,
          removed: diff.removed,
        })}
      </p>
      {(diff.hunks ?? []).map((hunk) => (
        <figure
          key={`${hunk.oldStart}-${hunk.newStart}`}
          className="overflow-x-auto rounded-md border border-border bg-card font-mono text-xs"
        >
          <figcaption className="border-border border-b bg-muted px-3 py-1 text-muted-foreground">
            {intl.formatMessage(m("files.diff.hunk"), {
              oldStart: hunk.oldStart,
              oldLines: hunk.oldLines,
              newStart: hunk.newStart,
              newLines: hunk.newLines,
            })}
          </figcaption>
          <ol>
            {(hunk.lines ?? []).map((line, i) => (
              <li
                // Lines repeat; their place in the stretch tells them apart.
                // biome-ignore lint/suspicious/noArrayIndexKey: lines of a stretch have no id but their order.
                key={i}
                className={cn(
                  "whitespace-pre px-3",
                  line.kind === "added" && "bg-success-subtle",
                  line.kind === "removed" && "bg-danger-subtle",
                )}
              >
                <span className="me-2 select-none text-muted-foreground" aria-hidden="true">
                  {line.kind === "added" ? "+" : line.kind === "removed" ? "-" : " "}
                </span>
                <span className="sr-only">
                  {intl.formatMessage(
                    line.kind === "added"
                      ? m("files.diff.addedLine")
                      : line.kind === "removed"
                        ? m("files.diff.removedLine")
                        : m("files.diff.sameLine"),
                  )}
                </span>
                {line.text}
              </li>
            ))}
          </ol>
        </figure>
      ))}
    </div>
  );
}
