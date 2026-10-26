import { useNavigate, useSearch } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { ErrorState } from "@/design/components/ui/states";
import { FiltersView } from "../filters";
import { useDomains, useFilters, useMailboxes } from "../hooks";
import { withMessages } from "../i18n";
import { t } from "../messages";
import { ListSkeleton, MailboxSelect, MailPage, NoDomains, NoMailboxes } from "../parts";

/** /mail/filters: a mailbox's filters, the rules that sort its incoming mail. */
function Filters({ adding }: { adding?: boolean }) {
  const intl = useIntl();
  const navigate = useNavigate();
  const search = useSearch({ strict: false }) as { mailbox?: unknown };
  const domains = useDomains();
  const mailboxes = useMailboxes();
  const filters = useFilters();
  const boxes = mailboxes.data ?? [];
  // Without a choice, the first mailbox that has filters, or else the first.
  const counts = new Map<string, number>();
  for (const f of filters.data ?? []) {
    counts.set(f.spec.mailbox, (counts.get(f.spec.mailbox) ?? 0) + 1);
  }
  const asked = typeof search.mailbox === "string" ? search.mailbox : "";
  const mailbox =
    boxes.find((b) => b.id === asked) ?? boxes.find((b) => counts.has(b.id)) ?? boxes[0];
  return (
    <MailPage
      title={intl.formatMessage(t("mail.filters.title"))}
      description={intl.formatMessage(t("mail.filters.description"))}
      back={{ to: "/mail", label: intl.formatMessage(t("mail.common.backToMail")) }}
    >
      {domains.isPending || mailboxes.isPending ? (
        <ListSkeleton />
      ) : mailboxes.isError ? (
        <ErrorState
          title={intl.formatMessage(t("mail.mailboxes.loadFailed"))}
          error={mailboxes.error}
          onRetry={() => void mailboxes.refetch()}
        />
      ) : (domains.data ?? []).length === 0 ? (
        <NoDomains />
      ) : !mailbox ? (
        <NoMailboxes />
      ) : (
        <>
          <MailboxSelect
            mailboxes={boxes}
            value={mailbox.id}
            onChange={(id) => void navigate({ to: "/mail/filters", search: { mailbox: id } })}
          />
          <FiltersView
            key={mailbox.id}
            mailbox={mailbox}
            {...(adding
              ? {
                  adding: true,
                  onEditorClosed: () =>
                    void navigate({ to: "/mail/filters", search: { mailbox: mailbox.id } }),
                }
              : {})}
          />
        </>
      )}
    </MailPage>
  );
}

export default withMessages(Filters);

/** /mail/filters/new: a mailbox's filters with a new filter's form open. */
export const NewFilter = withMessages(() => <Filters adding />);
