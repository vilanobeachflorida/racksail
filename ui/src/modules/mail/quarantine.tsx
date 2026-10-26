import { useQuery } from "@tanstack/react-query";
import { RefreshCw, ShieldCheck, ThumbsDown, ThumbsUp, Trash2, Undo2 } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { runAction } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import {
  getQuarantine,
  getQuarantined,
  getQueue,
  getQueueMessage,
  kinds,
  type MailMailbox,
  type MailServer,
} from "./api";
import { t } from "./messages";
import { MessageDialog, QueueTable, useKind, useMailFlow } from "./parts";

/** Where held messages are looked at: one mailbox's, or the whole server's. */
export type Held = { mailbox: MailMailbox } | { server: MailServer };

type Verb = "release" | "delete" | "spam" | "ham";

/**
 * The messages the spam filter holds, for a mailbox or the whole server:
 * read them, release those that aren't spam, delete the rest, and teach
 * the filter either way. Each is a change previewed before it applies.
 */
export function QuarantineView({ held }: { held: Held }) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const forMailbox = "mailbox" in held;
  const owner = forMailbox ? held.mailbox : held.server;
  const kindName = forMailbox ? kinds.mailbox : kinds.server;
  const kind = useKind(kindName);
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set());
  const [reading, setReading] = useState<string | null>(null);
  const messages = useQuery({
    queryKey: ["mail", "quarantine", owner.id],
    queryFn: async () =>
      forMailbox
        ? getQuarantine(api, owner.id)
        : (await getQueue(api)).filter((m) => m.queue === "hold"),
  });
  const flow = useMailFlow({
    onApplied: () => {
      setSelected(new Set());
      setReading(null);
    },
  });
  const action: Record<Verb, { name: string; input: (ids: string[]) => unknown }> = forMailbox
    ? {
        release: { name: "release_quarantined", input: (ids) => ({ ids }) },
        delete: { name: "delete_quarantined", input: (ids) => ({ ids }) },
        spam: { name: "learn", input: (ids) => ({ ids, as: "spam" }) },
        ham: { name: "learn", input: (ids) => ({ ids, as: "ham" }) },
      }
    : {
        release: { name: "release_messages", input: (ids) => ({ ids }) },
        delete: { name: "delete_messages", input: (ids) => ({ ids }) },
        spam: { name: "learn_messages", input: (ids) => ({ ids, as: "spam" }) },
        ham: { name: "learn_messages", input: (ids) => ({ ids, as: "ham" }) },
      };
  const may = (verb: Verb) => allowed(`${kindName}.${action[verb].name}`);
  const run = (verb: Verb, ids: string[]) => {
    if (!kind || ids.length === 0) {
      return;
    }
    const a = action[verb];
    const title = intl.formatMessage(t("mail.spam.change"), {
      verb,
      count: ids.length,
      address: forMailbox ? held.mailbox.spec.address : "",
    });
    void flow.preview(title, {
      send: (options) => runAction(api, kind, owner.id, a.name, a.input(ids), options),
    });
  };
  const buttons = (ids: string[], size: "sm" | "default" = "sm") => (
    <>
      {may("release") ? (
        <Button size={size} variant="outline" onClick={() => run("release", ids)}>
          <Undo2 aria-hidden="true" />
          {intl.formatMessage(t("mail.spam.release"))}
        </Button>
      ) : null}
      {may("ham") ? (
        <Button size={size} variant="outline" onClick={() => run("ham", ids)}>
          <ThumbsUp aria-hidden="true" />
          {intl.formatMessage(t("mail.spam.learnHam"))}
        </Button>
      ) : null}
      {may("spam") ? (
        <Button size={size} variant="outline" onClick={() => run("spam", ids)}>
          <ThumbsDown aria-hidden="true" />
          {intl.formatMessage(t("mail.spam.learnSpam"))}
        </Button>
      ) : null}
      {may("delete") ? (
        <Button size={size} variant="outline" onClick={() => run("delete", ids)}>
          <Trash2 aria-hidden="true" />
          {intl.formatMessage(t("mail.spam.delete"))}
        </Button>
      ) : null}
    </>
  );
  const list = messages.data ?? [];
  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="text-muted-foreground text-sm" aria-live="polite">
          {messages.isSuccess
            ? intl.formatMessage(t("mail.spam.count"), { count: list.length })
            : null}
        </p>
        <Button
          variant="outline"
          size="sm"
          onClick={() => void messages.refetch()}
          busy={messages.isFetching}
        >
          <RefreshCw aria-hidden="true" />
          {intl.formatMessage(t("mail.common.readAgain"))}
        </Button>
      </div>
      {messages.isPending ? (
        <Skeleton className="h-32 w-full" />
      ) : messages.isError ? (
        <ErrorState
          title={intl.formatMessage(t("mail.spam.loadFailed"))}
          error={messages.error}
          onRetry={() => void messages.refetch()}
        />
      ) : list.length === 0 ? (
        <EmptyState
          icon={ShieldCheck}
          title={intl.formatMessage(t("mail.spam.empty"))}
          description={intl.formatMessage(t("mail.spam.emptyHelp"))}
        />
      ) : (
        <>
          {selected.size > 0 ? (
            <div
              className="flex flex-wrap items-center gap-2"
              role="toolbar"
              aria-label={intl.formatMessage(t("mail.spam.selected"), { count: selected.size })}
            >
              <span className="text-sm">
                {intl.formatMessage(t("mail.spam.selected"), { count: selected.size })}
              </span>
              {buttons([...selected])}
            </div>
          ) : null}
          <QueueTable
            messages={list}
            selected={selected}
            onSelect={setSelected}
            onRead={setReading}
            label={intl.formatMessage(t("mail.spam.held"))}
          />
        </>
      )}
      <MessageDialog
        id={reading}
        load={(id) => (forMailbox ? getQuarantined(api, owner.id, id) : getQueueMessage(api, id))}
        onClose={() => setReading(null)}
        actions={(m) => buttons([m.id], "default")}
      />
      {flow.dialog}
    </div>
  );
}
