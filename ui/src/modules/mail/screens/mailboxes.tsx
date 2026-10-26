import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { Inbox, Plus } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import type { Resource } from "@/app/screens/resources/kinds";
import { PhaseBadge } from "@/app/screens/resources/values";
import { DataTable } from "@/design/components/data-table/data-table";
import type { Column } from "@/design/components/data-table/model";
import { Button } from "@/design/components/ui/button";
import { Badge } from "@/design/components/ui/display";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { useFormat } from "@/lib/format";
import { domainOf, kinds, type MailMailbox } from "../api";
import { useDomains, useMailboxes } from "../hooks";
import { withMessages } from "../i18n";
import { t } from "../messages";
import {
  DomainSelect,
  ListSkeleton,
  MailPage,
  NoDomains,
  phaseOf,
  Usage,
  useMailActions,
} from "../parts";

/** /mail/mailboxes: every mailbox the person can see, or a domain's. */
function Mailboxes() {
  const intl = useIntl();
  const f = useFormat();
  const navigate = useNavigate();
  const allowed = usePermission();
  const search = useSearch({ strict: false }) as { domain?: unknown };
  const domainId = typeof search.domain === "string" ? search.domain : "";
  const domains = useDomains();
  const mailboxes = useMailboxes();
  const actions = useMailActions();
  const domain = (domains.data ?? []).find((d) => d.id === domainId);
  const rows = (mailboxes.data ?? []).filter(
    (b) => !domain || domainOf(b.spec.address) === domain.spec.name,
  );
  const columns: Column<MailMailbox>[] = [
    {
      id: "address",
      header: intl.formatMessage(t("mail.mailboxes.column.address")),
      value: (b) => b.spec.address,
      sortable: true,
      width: "minmax(16rem, 2fr)",
      cell: (b) => (
        <span className="flex min-w-0 flex-col">
          <Link
            to={`/mail/mailboxes/${b.id}`}
            className="truncate rounded-sm font-medium text-primary underline-offset-4 hover:underline focus-visible:focus-ring"
          >
            {b.spec.address}
          </Link>
          {b.spec.name ? (
            <span className="truncate text-muted-foreground text-xs">{b.spec.name}</span>
          ) : null}
        </span>
      ),
    },
    {
      id: "usage",
      header: intl.formatMessage(t("mail.mailboxes.column.usage")),
      value: (b) => b.status?.usedBytes ?? 0,
      sortable: true,
      width: "minmax(12rem, 1.5fr)",
      cell: (b) => <Usage used={b.status?.usedBytes ?? 0} quota={b.status?.quotaBytes ?? 0} />,
    },
    {
      id: "login",
      header: intl.formatMessage(t("mail.mailboxes.column.lastLogin")),
      value: (b) => (b.status?.lastLogin ? new Date(b.status.lastLogin) : null),
      sortable: true,
      cell: (b) =>
        b.status?.lastLogin ? (
          <time dateTime={b.status.lastLogin} title={f.dateTime(new Date(b.status.lastLogin))}>
            {f.relative(new Date(b.status.lastLogin))}
          </time>
        ) : (
          <span className="text-muted-foreground">
            {intl.formatMessage(t("mail.mailboxes.never"))}
          </span>
        ),
    },
    {
      id: "phase",
      header: intl.formatMessage(t("mail.common.state")),
      value: (b) => (b.spec.suspended ? "suspended" : phaseOf(b)),
      sortable: true,
      cell: (b) => (
        <span className="flex flex-wrap items-center gap-2">
          <PhaseBadge phase={phaseOf(b)} />
          {b.spec.suspended ? (
            <Badge variant="warning">{intl.formatMessage(t("mail.common.suspended"))}</Badge>
          ) : null}
        </span>
      ),
    },
  ];
  const mayCreate = allowed(`${kinds.mailbox}.create`);
  const list = domains.data ?? [];
  return (
    <MailPage
      title={intl.formatMessage(t("mail.mailboxes.title"))}
      description={intl.formatMessage(t("mail.mailboxes.description"))}
      back={{ to: "/mail", label: intl.formatMessage(t("mail.common.backToMail")) }}
      actions={
        mayCreate && list.length > 0 ? (
          <Button asChild>
            <Link to="/mail/mailboxes/new" search={domainId ? { domain: domainId } : {}}>
              <Plus aria-hidden="true" />
              {intl.formatMessage(t("mail.mailboxes.add"))}
            </Link>
          </Button>
        ) : undefined
      }
    >
      {domains.isPending || mailboxes.isPending ? (
        <ListSkeleton />
      ) : domains.isError || mailboxes.isError ? (
        <ErrorState
          title={intl.formatMessage(t("mail.mailboxes.loadFailed"))}
          error={domains.error ?? mailboxes.error}
          onRetry={() => {
            void domains.refetch();
            void mailboxes.refetch();
          }}
        />
      ) : list.length === 0 ? (
        <NoDomains />
      ) : (
        <>
          <DomainSelect
            domains={list}
            value={domainId}
            label={intl.formatMessage(t("mail.mailboxes.domain"))}
            onChange={(id) => void navigate({ to: "/mail/mailboxes", search: { domain: id } })}
          />
          {rows.length === 0 ? (
            <EmptyState
              icon={Inbox}
              title={intl.formatMessage(t("mail.mailboxes.empty"))}
              description={intl.formatMessage(t("mail.mailboxes.emptyHelp"))}
            />
          ) : (
            <DataTable
              id="mail.mailboxes"
              label={intl.formatMessage(t("mail.mailboxes.title"))}
              rows={rows}
              rowKey={(b) => b.id}
              columns={columns}
              {...(allowed(`${kinds.mailbox}.suspend`) || allowed(`${kinds.mailbox}.unsuspend`)
                ? {
                    bulkActions: (selected: MailMailbox[], clear: () => void) => (
                      <>
                        {allowed(`${kinds.mailbox}.suspend`) ? (
                          <Button
                            size="sm"
                            variant="outline"
                            onClick={() =>
                              actions.launch(
                                kinds.mailbox,
                                selected as unknown as Resource[],
                                "suspend",
                                clear,
                              )
                            }
                          >
                            {intl.formatMessage(t("mail.mailboxes.suspend"))}
                          </Button>
                        ) : null}
                        {allowed(`${kinds.mailbox}.unsuspend`) ? (
                          <Button
                            size="sm"
                            variant="outline"
                            onClick={() =>
                              actions.launch(
                                kinds.mailbox,
                                selected as unknown as Resource[],
                                "unsuspend",
                                clear,
                              )
                            }
                          >
                            {intl.formatMessage(t("mail.mailboxes.unsuspend"))}
                          </Button>
                        ) : null}
                      </>
                    ),
                  }
                : {})}
            />
          )}
        </>
      )}
      {actions.dialog}
    </MailPage>
  );
}

export default withMessages(Mailboxes);
