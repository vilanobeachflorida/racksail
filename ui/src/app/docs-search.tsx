import { useQuery } from "@tanstack/react-query";
import { BookOpen, ExternalLink, Search } from "lucide-react";
import { type RefObject, useRef, useState } from "react";
import { useIntl } from "react-intl";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/design/components/ui/dialog";
import { Input } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { messages } from "./messages";
import { docsSearchMessages as m } from "./screens/messages";
import { minSearch, useSettledText } from "./screens/search/api";
import { useShell } from "./shell-state";
import { docsURL } from "./topbar";

export type DocHit = Schemas["DocHit"];

/** The sections of the documentation that match the text, best first. */
export async function searchDocs(api: ApiClient, q: string, limit = 8): Promise<DocHit[]> {
  const answer = await unwrap(api.GET("/api/v1/docs", { params: { query: { q, limit } } }));
  return answer.items ?? [];
}

function useDocsSearch(q: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["docs", q],
    queryFn: () => searchDocs(api, q),
    enabled: q.length >= minSearch,
    placeholderData: (previous) => previous,
    // The documentation comes with the panel, so an answer holds until the
    // panel is updated and the page loads again.
    staleTime: Number.POSITIVE_INFINITY,
  });
}

/** The search itself, which starts again with the shell's text each time the dialog opens. */
function DocsSearchBody({ field }: { field: RefObject<HTMLInputElement | null> }) {
  const intl = useIntl();
  const shell = useShell();
  const [text, setText] = useState(shell.docsQuery);
  const q = useSettledText(text).trim();
  const found = useDocsSearch(q);
  return (
    <div className="flex min-w-0 flex-col gap-4">
      <div className="relative">
        <Search
          className="pointer-events-none absolute start-3 top-1/2 size-4 -translate-y-1/2 text-muted-foreground"
          aria-hidden="true"
        />
        <Input
          ref={field}
          type="search"
          value={text}
          aria-label={intl.formatMessage(m.label)}
          placeholder={intl.formatMessage(m.placeholder)}
          className="ps-9"
          onChange={(e) => setText(e.target.value)}
        />
      </div>
      <div aria-live="polite">
        {q.length < minSearch ? (
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m.hint, { min: minSearch })}
          </p>
        ) : found.isPending ? (
          <div className="flex flex-col gap-2" aria-busy="true">
            <Skeleton className="h-5 w-48" />
            <Skeleton className="h-10 w-full" />
            <Skeleton className="h-5 w-40" />
            <Skeleton className="h-10 w-full" />
          </div>
        ) : found.isError ? (
          <ErrorState
            title={intl.formatMessage(m.failed)}
            error={found.error}
            onRetry={() => void found.refetch()}
          />
        ) : found.data.length === 0 ? (
          <EmptyState
            icon={BookOpen}
            title={intl.formatMessage(m.none, { q })}
            description={intl.formatMessage(m.noneHelp)}
          />
        ) : (
          <ul
            aria-label={intl.formatMessage(m.results)}
            className="flex flex-col divide-y divide-border rounded-lg border border-border"
          >
            {found.data.map((hit) => (
              <li key={hit.link} className="flex min-w-0 flex-col gap-1 px-4 py-3">
                <a
                  href={hit.link}
                  target="_blank"
                  rel="noreferrer"
                  className="rounded-sm font-medium text-primary underline-offset-4 hover:underline focus-visible:focus-ring"
                >
                  {hit.title}
                </a>
                <p className="break-words text-muted-foreground text-sm">{hit.snippet}</p>
              </li>
            ))}
          </ul>
        )}
      </div>
      <a
        href={docsURL}
        target="_blank"
        rel="noreferrer"
        className="inline-flex items-center gap-1 self-start rounded-sm text-primary text-sm underline-offset-4 hover:underline focus-visible:focus-ring"
      >
        {intl.formatMessage(m.site)}
        <ExternalLink className="size-3.5 rtl:-scale-x-100" aria-hidden="true" />
      </a>
    </div>
  );
}

/**
 * Searches the documentation the panel carries, in the index the
 * assistant searches too, whether the assistant is on or not; each section
 * found opens on the documentation site.
 */
export default function DocsSearch() {
  const intl = useIntl();
  const shell = useShell();
  const field = useRef<HTMLInputElement>(null);
  return (
    <Dialog open={shell.docsOpen} onOpenChange={shell.setDocsOpen}>
      <DialogContent
        className="sm:max-w-xl"
        // The dialog puts focus in the field itself, rather than the field
        // taking it as it mounts, so it knows to bring focus back should
        // anything take it as the dialog opens, such as a menu closing.
        onOpenAutoFocus={(event) => {
          event.preventDefault();
          field.current?.focus();
        }}
        onCloseAutoFocus={(event) => {
          const back = shell.docsReturn;
          if (back?.isConnected) {
            event.preventDefault();
            back.focus();
          }
        }}
      >
        <DialogHeader>
          <DialogTitle>{intl.formatMessage(messages.helpSearch)}</DialogTitle>
          <DialogDescription>{intl.formatMessage(m.description)}</DialogDescription>
        </DialogHeader>
        <DocsSearchBody field={field} />
      </DialogContent>
    </Dialog>
  );
}
