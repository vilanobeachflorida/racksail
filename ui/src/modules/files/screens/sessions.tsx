import { useQuery } from "@tanstack/react-query";
import { useSearch } from "@tanstack/react-router";
import { History, Play } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import { Terminal, type TerminalTransport } from "@/design/components/terminal";
import { Button } from "@/design/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/design/components/ui/dialog";
import { Badge } from "@/design/components/ui/display";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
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
import { filesKey, type TerminalSession, transcript, useSessions } from "../api";
import { FilesPage, FilesScreen, ListSkeleton, m } from "../parts";

/**
 * A terminal that plays back what a root terminal showed, without a
 * connection: what is typed into it goes nowhere.
 */
export function replayTransport(data: Uint8Array): TerminalTransport {
  const listeners = {
    data: new Set<(d: string | Uint8Array) => void>(),
    open: new Set<() => void>(),
  };
  queueMicrotask(() => {
    for (const l of listeners.open) {
      l();
    }
    for (const l of listeners.data) {
      l(data);
    }
  });
  return {
    send: () => {},
    answer: () => {},
    resize: () => {},
    onData: (listener) => {
      listeners.data.add(listener);
      return () => listeners.data.delete(listener);
    },
    onOpen: (listener) => {
      listeners.open.add(listener);
      return () => listeners.open.delete(listener);
    },
    onClose: () => () => {},
    close: () => {},
  };
}

/** Decodes the base64 a transcript comes in. */
function bytesOf(data: string): Uint8Array {
  const raw = atob(data);
  const out = new Uint8Array(raw.length);
  for (let i = 0; i < raw.length; i++) {
    out[i] = raw.charCodeAt(i);
  }
  return out;
}

/** What a root terminal showed, played back. */
function Replay({ session, onClose }: { session: TerminalSession; onClose: () => void }) {
  const intl = useIntl();
  const api = useApi();
  const format = useFormat();
  const shown = useQuery({
    queryKey: [...filesKey, "transcript", session.id],
    queryFn: () => transcript(api, session.id),
  });
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="max-w-4xl">
        <DialogHeader>
          <DialogTitle>
            {intl.formatMessage(m("files.sessions.replayTitle"), {
              who: session.actorName ?? session.actor,
            })}
          </DialogTitle>
          <DialogDescription>
            {intl.formatMessage(m("files.sessions.replayHelp"), {
              when: format.dateTime(new Date(session.started)),
            })}
          </DialogDescription>
        </DialogHeader>
        {shown.isPending ? (
          <ListSkeleton rows={8} />
        ) : shown.isError ? (
          <ErrorState
            title={intl.formatMessage(m("files.sessions.replayFailed"))}
            error={shown.error}
            onRetry={() => void shown.refetch()}
          />
        ) : (
          <Terminal
            label={intl.formatMessage(m("files.sessions.replayLabel"))}
            connect={() => replayTransport(bytesOf(shown.data.data))}
            className="h-[60vh] w-full"
          />
        )}
        {session.truncated ? (
          <p className="text-muted-foreground text-xs">
            {intl.formatMessage(m("files.sessions.truncated"))}
          </p>
        ) : null}
      </DialogContent>
    </Dialog>
  );
}

/** The terminal log: who opened which terminal, from where, when and for how long. */
export function SessionLog({ account }: { account: string }) {
  const intl = useIntl();
  const format = useFormat();
  const sessions = useSessions(account);
  const [replaying, setReplaying] = useState<TerminalSession | null>(null);
  if (sessions.isPending) {
    return <ListSkeleton />;
  }
  if (sessions.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("files.sessions.loadFailed"))}
        error={sessions.error}
        onRetry={() => void sessions.refetch()}
      />
    );
  }
  const list = sessions.data ?? [];
  if (list.length === 0) {
    return (
      <EmptyState
        icon={History}
        title={intl.formatMessage(m("files.sessions.none"))}
        description={intl.formatMessage(m("files.sessions.noneHelp"))}
      />
    );
  }
  return (
    <>
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>{intl.formatMessage(m("files.sessions.what"))}</TableHead>
            <TableHead>{intl.formatMessage(m("files.sessions.who"))}</TableHead>
            <TableHead>{intl.formatMessage(m("files.sessions.when"))}</TableHead>
            <TableHead>{intl.formatMessage(m("files.sessions.howLong"))}</TableHead>
            <TableHead>{intl.formatMessage(m("files.sessions.ended"))}</TableHead>
            <TableHead>
              <span className="sr-only">{intl.formatMessage(m("files.browser.actions"))}</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {list.map((s) => {
            const seconds = s.ended
              ? Math.max(0, (Date.parse(s.ended) - Date.parse(s.started)) / 1000)
              : null;
            return (
              <TableRow key={s.id}>
                <TableCell>
                  {s.kind === "root" ? (
                    <Badge variant="warning">{intl.formatMessage(m("files.sessions.root"))}</Badge>
                  ) : (
                    intl.formatMessage(m("files.sessions.shellOf"), { slug: s.slug ?? "" })
                  )}
                </TableCell>
                <TableCell>
                  <span className="block">{s.actorName ?? s.actor}</span>
                  {s.from ? (
                    <span className="block text-muted-foreground text-xs">{s.from}</span>
                  ) : null}
                </TableCell>
                <TableCell>
                  <time dateTime={s.started}>{format.dateTime(new Date(s.started))}</time>
                </TableCell>
                <TableCell>
                  {seconds === null
                    ? intl.formatMessage(m("files.sessions.open"))
                    : intl.formatMessage(m("files.sessions.duration"), {
                        minutes: Math.floor(seconds / 60),
                        seconds: Math.round(seconds % 60),
                      })}
                </TableCell>
                <TableCell>
                  {s.reason
                    ? intl.formatMessage(m("files.sessions.reason"), { reason: s.reason })
                    : ""}
                </TableCell>
                <TableCell className="text-end">
                  {s.logged && s.ended ? (
                    <Button
                      aria-haspopup="dialog"
                      size="sm"
                      variant="outline"
                      onClick={() => setReplaying(s)}
                    >
                      <Play aria-hidden="true" />
                      {intl.formatMessage(m("files.sessions.replay"))}
                    </Button>
                  ) : null}
                </TableCell>
              </TableRow>
            );
          })}
        </TableBody>
      </Table>
      {replaying ? <Replay session={replaying} onClose={() => setReplaying(null)} /> : null}
    </>
  );
}

/** /files/sessions: the terminal log. */
function Sessions() {
  const intl = useIntl();
  const allowed = usePermission();
  const search = useSearch({ strict: false }) as { account?: unknown };
  const account = typeof search.account === "string" ? search.account : "";
  usePageTitle(intl.formatMessage(m("files.sessions.title")));
  return (
    <FilesPage
      title={intl.formatMessage(m("files.sessions.title"))}
      description={intl.formatMessage(m("files.sessions.description"))}
    >
      {allowed("files.session.read") ? (
        <SessionLog account={account} />
      ) : (
        <EmptyState
          icon={History}
          title={intl.formatMessage(m("files.sessions.denied"))}
          description={intl.formatMessage(m("files.sessions.deniedHelp"))}
        />
      )}
    </FilesPage>
  );
}

export default function SessionsScreen() {
  return (
    <FilesScreen>
      <Sessions />
    </FilesScreen>
  );
}
