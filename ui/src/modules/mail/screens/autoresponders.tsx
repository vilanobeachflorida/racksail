import { Link, useNavigate } from "@tanstack/react-router";
import { Plus, Reply } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { PhaseBadge } from "@/app/screens/resources/values";
import { DataTable } from "@/design/components/data-table/data-table";
import type { Column } from "@/design/components/data-table/model";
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
import { useFormat } from "@/lib/format";
import { kinds, type MailAutoresponder, type MailMailbox } from "../api";
import { AutoresponderForm } from "../autoresponder";
import { useAutoresponders, useMailboxes } from "../hooks";
import { withMessages } from "../i18n";
import { t } from "../messages";
import { ListSkeleton, MailboxSelect, MailPage, NoMailboxes, phaseOf } from "../parts";

/** A new automatic reply, or new settings for one, in a dialog. */
function ReplyEditor({
  mailboxes,
  responders,
  responder,
  onClose,
}: {
  mailboxes: readonly MailMailbox[];
  responders: readonly MailAutoresponder[];
  responder?: MailAutoresponder;
  onClose: () => void;
}) {
  const intl = useIntl();
  // A mailbox has one automatic reply, so a new one is for those without.
  const free = mailboxes.filter((b) => !responders.some((r) => r.spec.mailbox === b.id));
  const [chosen, setChosen] = useState(responder?.spec.mailbox ?? free[0]?.id ?? "");
  const mailbox = mailboxes.find((b) => b.id === chosen);
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="max-w-2xl">
        <DialogHeader>
          <DialogTitle>
            {intl.formatMessage(responder ? t("mail.replies.edit") : t("mail.replies.new"))}
          </DialogTitle>
          <DialogDescription>{intl.formatMessage(t("mail.replies.editorHelp"))}</DialogDescription>
        </DialogHeader>
        <div className="flex max-h-[70vh] flex-col gap-4 overflow-y-auto">
          {responder ? null : free.length === 0 ? (
            <p className="text-sm">{intl.formatMessage(t("mail.replies.allHave"))}</p>
          ) : (
            <MailboxSelect mailboxes={free} value={chosen} onChange={setChosen} />
          )}
          {mailbox ? (
            <AutoresponderForm
              key={mailbox.id}
              mailbox={mailbox}
              responder={responder}
              onDone={onClose}
            />
          ) : null}
        </div>
      </DialogContent>
    </Dialog>
  );
}

/** /mail/autoresponders: every automatic reply, on or off, and when each answers. */
function Autoresponders({ adding }: { adding?: boolean }) {
  const intl = useIntl();
  const f = useFormat();
  const navigate = useNavigate();
  const allowed = usePermission();
  const mailboxes = useMailboxes();
  const replies = useAutoresponders();
  const [editing, setEditing] = useState<MailAutoresponder | "new" | null>(adding ? "new" : null);
  const boxes = mailboxes.data ?? [];
  const list = replies.data ?? [];
  const address = (id: string) => boxes.find((b) => b.id === id)?.spec.address ?? id;
  const close = () => {
    setEditing(null);
    if (adding) {
      void navigate({ to: "/mail/autoresponders" });
    }
  };
  const when = (r: MailAutoresponder) => {
    const s = r.spec.starts ? f.dateTime(new Date(r.spec.starts)) : "";
    const e = r.spec.ends ? f.dateTime(new Date(r.spec.ends)) : "";
    return intl.formatMessage(t("mail.replies.between"), {
      starts: s,
      ends: e,
      from: s ? "yes" : "no",
      until: e ? "yes" : "no",
    });
  };
  const columns: Column<MailAutoresponder>[] = [
    {
      id: "mailbox",
      header: intl.formatMessage(t("mail.replies.column.mailbox")),
      value: (r) => address(r.spec.mailbox),
      sortable: true,
      width: "minmax(14rem, 1.5fr)",
      cell: (r) => (
        <Link
          to={`/mail/mailboxes/${r.spec.mailbox}`}
          search={{ tab: "reply" }}
          className="truncate rounded-sm font-medium text-primary underline-offset-4 hover:underline focus-visible:focus-ring"
        >
          {address(r.spec.mailbox)}
        </Link>
      ),
    },
    {
      id: "subject",
      header: intl.formatMessage(t("mail.replies.column.subject")),
      value: (r) => r.spec.subject,
      sortable: true,
      width: "minmax(12rem, 2fr)",
    },
    {
      id: "when",
      header: intl.formatMessage(t("mail.replies.column.when")),
      value: (r) => r.spec.starts ?? "",
      cell: (r) => <span className="text-sm">{when(r)}</span>,
      width: "minmax(12rem, 1.5fr)",
    },
    {
      id: "mode",
      header: intl.formatMessage(t("mail.common.state")),
      value: (r) => r.spec.mode ?? "on",
      sortable: true,
      cell: (r) => (
        <span className="flex flex-wrap items-center gap-2">
          <PhaseBadge phase={phaseOf(r)} />
          {r.spec.mode === "off" ? (
            <Badge variant="neutral">{intl.formatMessage(t("mail.common.off"))}</Badge>
          ) : null}
        </span>
      ),
    },
    {
      id: "actions",
      header: intl.formatMessage(t("mail.common.actions")),
      width: "8rem",
      align: "end",
      cell: (r) =>
        allowed(`${kinds.autoresponder}.update`) ? (
          <Button aria-haspopup="dialog" size="sm" variant="outline" onClick={() => setEditing(r)}>
            {intl.formatMessage(t("mail.common.change"))}
          </Button>
        ) : null,
    },
  ];
  return (
    <MailPage
      title={intl.formatMessage(t("mail.replies.title"))}
      description={intl.formatMessage(t("mail.replies.description"))}
      back={{ to: "/mail", label: intl.formatMessage(t("mail.common.backToMail")) }}
      actions={
        allowed(`${kinds.autoresponder}.create`) && boxes.length > 0 ? (
          <Button aria-haspopup="dialog" onClick={() => setEditing("new")}>
            <Plus aria-hidden="true" />
            {intl.formatMessage(t("mail.replies.add"))}
          </Button>
        ) : undefined
      }
    >
      {mailboxes.isPending || replies.isPending ? (
        <ListSkeleton />
      ) : mailboxes.isError || replies.isError ? (
        <ErrorState
          title={intl.formatMessage(t("mail.replies.loadFailed"))}
          error={mailboxes.error ?? replies.error}
          onRetry={() => {
            void mailboxes.refetch();
            void replies.refetch();
          }}
        />
      ) : boxes.length === 0 ? (
        <NoMailboxes />
      ) : list.length === 0 ? (
        <EmptyState
          icon={Reply}
          title={intl.formatMessage(t("mail.replies.empty"))}
          description={intl.formatMessage(t("mail.replies.emptyHelp"))}
        />
      ) : (
        <DataTable
          id="mail.autoresponders"
          label={intl.formatMessage(t("mail.replies.title"))}
          rows={list}
          rowKey={(r) => r.id}
          columns={columns}
        />
      )}
      {editing && boxes.length > 0 ? (
        <ReplyEditor
          key={editing === "new" ? "new" : editing.id}
          mailboxes={boxes}
          responders={list}
          {...(editing === "new" ? {} : { responder: editing })}
          onClose={close}
        />
      ) : null}
    </MailPage>
  );
}

export default withMessages(Autoresponders);

/** /mail/autoresponders/new: the list with a new reply's form open. */
export const NewAutoresponder = withMessages(() => <Autoresponders adding />);
