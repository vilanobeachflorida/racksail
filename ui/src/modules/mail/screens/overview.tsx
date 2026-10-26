import { Link } from "@tanstack/react-router";
import {
  ChartColumn,
  ChevronRight,
  Filter,
  Forward,
  Inbox,
  ListChecks,
  type LucideIcon,
  Plus,
  Reply,
  Route,
  ShieldAlert,
  Timer,
} from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { PhaseBadge } from "@/app/screens/resources/values";
import { DataTable } from "@/design/components/data-table/data-table";
import type { Column } from "@/design/components/data-table/model";
import { Button } from "@/design/components/ui/button";
import { Badge } from "@/design/components/ui/display";
import { ErrorState } from "@/design/components/ui/states";
import { domainOf, kinds, type MailDomain } from "../api";
import { useAliases, useDomains, useMailboxes } from "../hooks";
import { withMessages } from "../i18n";
import { t } from "../messages";
import { ListSkeleton, MailPage, NoDomains, phaseOf, Section } from "../parts";

/** A place of the module the overview leads to. */
function Place({
  to,
  icon: Icon,
  title,
  description,
}: {
  to: string;
  icon: LucideIcon;
  title: string;
  description: string;
}) {
  return (
    <li>
      <Link
        to={to}
        className="flex h-full items-start gap-3 rounded-lg border border-border bg-card p-4 hover:bg-accent focus-visible:focus-ring"
      >
        <Icon className="mt-0.5 size-5 shrink-0 text-muted-foreground" aria-hidden="true" />
        <span className="flex min-w-0 flex-1 flex-col gap-0.5">
          <span className="font-medium">{title}</span>
          <span className="text-muted-foreground text-sm">{description}</span>
        </span>
        <ChevronRight
          className="mt-0.5 size-4 shrink-0 text-muted-foreground rtl:rotate-180"
          aria-hidden="true"
        />
      </Link>
    </li>
  );
}

/** The mail domains, with what each holds and how it stands. */
function DomainsTable({ domains }: { domains: readonly MailDomain[] }) {
  const intl = useIntl();
  const mailboxes = useMailboxes();
  const aliases = useAliases();
  const count = (addresses: readonly string[], name: string) =>
    addresses.filter((a) => domainOf(a) === name).length;
  const boxes = (mailboxes.data ?? []).map((b) => b.spec.address);
  const forwards = (aliases.data ?? []).map((a) => a.spec.address);
  const columns: Column<MailDomain>[] = [
    {
      id: "name",
      header: intl.formatMessage(t("mail.domains.column.name")),
      value: (d) => d.spec.name,
      sortable: true,
      width: "minmax(14rem, 2fr)",
      cell: (d) => (
        <span className="flex min-w-0 items-center gap-2">
          <Link
            to={`/mail/domains/${d.id}`}
            className="truncate rounded-sm font-medium text-primary underline-offset-4 hover:underline focus-visible:focus-ring"
          >
            {d.spec.name}
          </Link>
          {d.spec.suspended ? (
            <Badge variant="warning">{intl.formatMessage(t("mail.common.suspended"))}</Badge>
          ) : null}
        </span>
      ),
    },
    {
      id: "mailboxes",
      header: intl.formatMessage(t("mail.domains.column.mailboxes")),
      value: (d) => count(boxes, d.spec.name),
      sortable: true,
      align: "end",
      width: "minmax(7rem, 1fr)",
    },
    {
      id: "aliases",
      header: intl.formatMessage(t("mail.domains.column.aliases")),
      value: (d) => count(forwards, d.spec.name),
      sortable: true,
      align: "end",
      width: "minmax(7rem, 1fr)",
    },
    {
      id: "dmarc",
      header: intl.formatMessage(t("mail.domains.column.dmarc")),
      value: (d) => d.spec.dmarc?.policy ?? "none",
      sortable: true,
      cell: (d) =>
        intl.formatMessage(t("mail.domain.dmarcPolicy"), {
          policy: d.spec.dmarc?.policy ?? "none",
        }),
    },
    {
      id: "phase",
      header: intl.formatMessage(t("mail.common.state")),
      value: (d) => phaseOf(d),
      sortable: true,
      cell: (d) => <PhaseBadge phase={phaseOf(d)} />,
    },
  ];
  return (
    <DataTable
      id="mail.domains"
      label={intl.formatMessage(t("mail.domains.title"))}
      rows={domains}
      rowKey={(d) => d.id}
      columns={columns}
      maxHeight="28rem"
    />
  );
}

/**
 * /mail: the mail domains first, then the places that manage what they
 * hold and the tools that keep mail arriving.
 */
function Overview() {
  const intl = useIntl();
  const allowed = usePermission();
  const domains = useDomains();
  const places: { to: string; icon: LucideIcon; title: string; description: string }[] = [
    {
      to: "/mail/mailboxes",
      icon: Inbox,
      title: intl.formatMessage(t("mail.overview.mailboxes")),
      description: intl.formatMessage(t("mail.overview.mailboxesHelp")),
    },
    {
      to: "/mail/aliases",
      icon: Forward,
      title: intl.formatMessage(t("mail.overview.aliases")),
      description: intl.formatMessage(t("mail.overview.aliasesHelp")),
    },
    {
      to: "/mail/autoresponders",
      icon: Reply,
      title: intl.formatMessage(t("mail.overview.autoresponders")),
      description: intl.formatMessage(t("mail.overview.autorespondersHelp")),
    },
    {
      to: "/mail/filters",
      icon: Filter,
      title: intl.formatMessage(t("mail.overview.filters")),
      description: intl.formatMessage(t("mail.overview.filtersHelp")),
    },
  ];
  const tools: typeof places = [
    {
      to: "/mail/spam",
      icon: ShieldAlert,
      title: intl.formatMessage(t("mail.overview.spam")),
      description: intl.formatMessage(t("mail.overview.spamHelp")),
    },
    {
      to: "/mail/deliverability",
      icon: ListChecks,
      title: intl.formatMessage(t("mail.overview.deliverability")),
      description: intl.formatMessage(t("mail.overview.deliverabilityHelp")),
    },
    {
      to: "/mail/trace",
      icon: Route,
      title: intl.formatMessage(t("mail.overview.trace")),
      description: intl.formatMessage(t("mail.overview.traceHelp")),
    },
    {
      to: "/mail/reports",
      icon: ChartColumn,
      title: intl.formatMessage(t("mail.overview.reports")),
      description: intl.formatMessage(t("mail.overview.reportsHelp")),
    },
  ];
  if (allowed(`${kinds.server}.read`)) {
    tools.push({
      to: "/mail/queue",
      icon: Timer,
      title: intl.formatMessage(t("mail.overview.queue")),
      description: intl.formatMessage(t("mail.overview.queueHelp")),
    });
  }
  const list = domains.data ?? [];
  return (
    <MailPage
      title={intl.formatMessage(t("mail.overview.title"))}
      description={intl.formatMessage(t("mail.overview.description"))}
      actions={
        allowed(`${kinds.domain}.create`) && list.length > 0 ? (
          <Button asChild>
            <Link to="/mail/domains/new">
              <Plus aria-hidden="true" />
              {intl.formatMessage(t("mail.domains.add"))}
            </Link>
          </Button>
        ) : undefined
      }
    >
      <section className="flex flex-col gap-3" aria-labelledby="mail-domains">
        <h2 id="mail-domains" className="font-semibold text-lg">
          {intl.formatMessage(t("mail.domains.title"))}
        </h2>
        {domains.isPending ? (
          <ListSkeleton />
        ) : domains.isError ? (
          <ErrorState
            title={intl.formatMessage(t("mail.domains.loadFailed"))}
            error={domains.error}
            onRetry={() => void domains.refetch()}
          />
        ) : list.length === 0 ? (
          <NoDomains />
        ) : (
          <DomainsTable domains={list} />
        )}
      </section>
      <div className="grid gap-6 lg:grid-cols-2">
        <Section title={intl.formatMessage(t("mail.overview.manage"))}>
          <ul className="grid gap-2">
            {places.map((p) => (
              <Place key={p.to} {...p} />
            ))}
          </ul>
        </Section>
        <Section title={intl.formatMessage(t("mail.overview.tools"))}>
          <ul className="grid gap-2">
            {tools.map((p) => (
              <Place key={p.to} {...p} />
            ))}
          </ul>
        </Section>
      </div>
    </MailPage>
  );
}

export default withMessages(Overview);
