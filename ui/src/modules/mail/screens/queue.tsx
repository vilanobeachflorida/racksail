import { useQuery } from "@tanstack/react-query";
import { CircleCheck, Pause, Play, RefreshCw, RotateCw, Timer, Trash2 } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { runAction } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import { Field } from "@/design/components/ui/field";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { getQueue, getQueueMessage, kinds } from "../api";
import { useServer } from "../hooks";
import { withMessages } from "../i18n";
import { t } from "../messages";
import { ListSkeleton, MailPage, MessageDialog, QueueTable, useKind, useMailFlow } from "../parts";

type Verb = "flush" | "hold" | "release" | "delete";

const actionOf: Record<Verb, string> = {
  flush: "flush_queue",
  hold: "hold_messages",
  release: "release_messages",
  delete: "delete_messages",
};

const states = ["all", "deferred", "hold", "active"] as const;
type State = (typeof states)[number];

/**
 * /mail/queue: the messages waiting to go out, why each waits, and what to
 * do about them: retry now, hold, release or delete, each previewed first.
 * The queue isn't kept by the panel, so it is read when asked.
 */
function Queue() {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const server = useServer();
  const kind = useKind(kinds.server);
  const [state, setState] = useState<State>("all");
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set());
  const [reading, setReading] = useState<string | null>(null);
  const queue = useQuery({
    queryKey: ["mail", "queue"],
    queryFn: () => getQueue(api),
    enabled: Boolean(server.data),
  });
  const flow = useMailFlow({
    onApplied: () => {
      setSelected(new Set());
      setReading(null);
    },
  });
  const srv = server.data;
  const may = (verb: Verb) => allowed(`${kinds.server}.${actionOf[verb]}`);
  const run = (verb: Verb, ids: string[]) => {
    if (!kind || !srv) {
      return;
    }
    const title = intl.formatMessage(t("mail.queue.change"), { verb, count: ids.length });
    void flow.preview(title, {
      send: (options) =>
        runAction(
          api,
          kind,
          srv.id,
          actionOf[verb],
          verb === "flush" ? undefined : { ids },
          options,
        ),
    });
  };
  const all = queue.data ?? [];
  const shown = state === "all" ? all : all.filter((m) => m.queue === state);
  const waiting = all.filter((m) => m.queue === "deferred").length;
  const held = all.filter((m) => m.queue === "hold").length;
  const buttons = (ids: string[], size: "sm" | "default" = "sm") => (
    <>
      {may("hold") ? (
        <Button size={size} variant="outline" onClick={() => run("hold", ids)}>
          <Pause aria-hidden="true" />
          {intl.formatMessage(t("mail.queue.hold"))}
        </Button>
      ) : null}
      {may("release") ? (
        <Button size={size} variant="outline" onClick={() => run("release", ids)}>
          <Play aria-hidden="true" />
          {intl.formatMessage(t("mail.queue.release"))}
        </Button>
      ) : null}
      {may("delete") ? (
        <Button size={size} variant="outline" onClick={() => run("delete", ids)}>
          <Trash2 aria-hidden="true" />
          {intl.formatMessage(t("mail.queue.delete"))}
        </Button>
      ) : null}
    </>
  );
  return (
    <MailPage
      title={intl.formatMessage(t("mail.queue.title"))}
      description={intl.formatMessage(t("mail.queue.description"))}
      back={{ to: "/mail", label: intl.formatMessage(t("mail.common.backToMail")) }}
      actions={
        srv ? (
          <>
            {may("flush") ? (
              <Button onClick={() => run("flush", [])} disabled={all.length === 0}>
                <RotateCw aria-hidden="true" />
                {intl.formatMessage(t("mail.queue.retryAll"))}
              </Button>
            ) : null}
            <Button variant="outline" onClick={() => void queue.refetch()} busy={queue.isFetching}>
              <RefreshCw aria-hidden="true" />
              {intl.formatMessage(t("mail.common.readAgain"))}
            </Button>
          </>
        ) : undefined
      }
    >
      {server.isPending ? (
        <ListSkeleton />
      ) : server.isError ? (
        <ErrorState
          title={intl.formatMessage(t("mail.queue.loadFailed"))}
          error={server.error}
          onRetry={() => void server.refetch()}
        />
      ) : !srv ? (
        <EmptyState
          icon={Timer}
          title={intl.formatMessage(t("mail.queue.notSetUp"))}
          description={intl.formatMessage(t("mail.queue.notSetUpHelp"))}
        />
      ) : queue.isPending ? (
        <ListSkeleton />
      ) : queue.isError ? (
        <ErrorState
          title={intl.formatMessage(t("mail.queue.loadFailed"))}
          error={queue.error}
          onRetry={() => void queue.refetch()}
        />
      ) : (
        <>
          <div className="flex flex-wrap items-end justify-between gap-3">
            <Field label={intl.formatMessage(t("mail.queue.show"))} className="w-56">
              {(control) => (
                <Select value={state} onValueChange={(v) => setState(v as State)}>
                  <SelectTrigger {...control}>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {states.map((s) => (
                      <SelectItem key={s} value={s}>
                        {intl.formatMessage(t("mail.queue.filter"), { state: s })}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              )}
            </Field>
            <p className="text-muted-foreground text-sm" aria-live="polite">
              {intl.formatMessage(t("mail.queue.counts"), { total: all.length, waiting, held })}
            </p>
          </div>
          {shown.length === 0 ? (
            <EmptyState
              icon={CircleCheck}
              title={intl.formatMessage(t("mail.queue.empty"))}
              description={intl.formatMessage(t("mail.queue.emptyHelp"))}
            />
          ) : (
            <>
              {selected.size > 0 ? (
                <div
                  className="flex flex-wrap items-center gap-2"
                  role="toolbar"
                  aria-label={intl.formatMessage(t("mail.queue.selected"), {
                    count: selected.size,
                  })}
                >
                  <span className="text-sm">
                    {intl.formatMessage(t("mail.queue.selected"), { count: selected.size })}
                  </span>
                  {buttons([...selected])}
                </div>
              ) : null}
              <QueueTable
                messages={shown}
                selected={selected}
                onSelect={setSelected}
                onRead={setReading}
                label={intl.formatMessage(t("mail.queue.title"))}
              />
            </>
          )}
        </>
      )}
      <MessageDialog
        id={reading}
        load={(id) => getQueueMessage(api, id)}
        onClose={() => setReading(null)}
        actions={(m) => buttons([m.id], "default")}
      />
      {flow.dialog}
    </MailPage>
  );
}

export default withMessages(Queue);
