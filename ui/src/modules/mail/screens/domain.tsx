import { Link, useParams } from "@tanstack/react-router";
import { Plus } from "lucide-react";
import type { ReactNode } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { isMissing } from "@/app/screens/resources/queries";
import { PhaseBadge } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Badge } from "@/design/components/ui/display";
import { ErrorState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useFormat } from "@/lib/format";
import { domainOf, kinds, type MailDomain } from "../api";
import { Checklist, RecordsTable } from "../checklist";
import { ResourceScreen } from "../detail";
import { useAliases, useDomain, useMailboxes } from "../hooks";
import { withMessages } from "../i18n";
import { t } from "../messages";
import { BackLink, ListSkeleton, phaseOf, Section, Usage } from "../parts";
import { ReportsView } from "../reports";
import { TraceView } from "../trace";

/** A term and what it is set to. */
function Setting({ term, children }: { term: string; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-0.5 sm:flex-row sm:gap-4">
      <dt className="text-muted-foreground text-sm sm:w-56 sm:shrink-0">{term}</dt>
      <dd className="min-w-0 break-words text-sm">{children}</dd>
    </div>
  );
}

/** What a domain is set to, in words. */
function DomainSettings({ domain }: { domain: MailDomain }) {
  const intl = useIntl();
  const f = useFormat();
  const s = domain.spec;
  const st = domain.status;
  const off = intl.formatMessage(t("mail.common.off"));
  const on = intl.formatMessage(t("mail.common.on"));
  const signing = (st?.dkim ?? []).find((k) => k.state === "signing");
  return (
    <dl className="flex flex-col gap-2">
      <Setting term={intl.formatMessage(t("mail.domain.catchAll"))}>
        {s.catchAll || intl.formatMessage(t("mail.domain.catchAllNone"))}
      </Setting>
      <Setting term={intl.formatMessage(t("mail.domain.dns"))}>
        {intl.formatMessage(t("mail.domain.dnsMode"), { mode: s.dns ?? "auto" })}
      </Setting>
      <Setting term={intl.formatMessage(t("mail.domain.dkim"))}>
        {s.dkim?.mode === "off"
          ? off
          : intl.formatMessage(t("mail.domain.dkimSigning"), {
              selector: signing?.selector ?? s.dkim?.selector ?? "",
              algorithm: s.dkim?.algorithm ?? "rsa",
            })}
        {s.dkim?.rotatedAt ? (
          <span className="block text-muted-foreground text-xs">
            {intl.formatMessage(t("mail.domain.rotatedAt"), {
              time: f.dateTime(new Date(s.dkim.rotatedAt)),
            })}
          </span>
        ) : null}
        {st?.rotationDue ? (
          <Badge variant="warning" className="mt-1">
            {intl.formatMessage(t("mail.domain.rotationDue"))}
          </Badge>
        ) : null}
      </Setting>
      <Setting term={intl.formatMessage(t("mail.domain.spf"))}>
        {intl.formatMessage(t("mail.domain.spfPolicy"), { policy: s.spf?.policy ?? "softfail" })}
      </Setting>
      <Setting term={intl.formatMessage(t("mail.domain.dmarc"))}>
        {intl.formatMessage(t("mail.domain.dmarcPolicy"), { policy: s.dmarc?.policy ?? "none" })}
        {s.dmarc?.reports === "off" ? null : (
          <span className="block text-muted-foreground text-xs">
            {intl.formatMessage(t("mail.domain.dmarcReports"))}
          </span>
        )}
      </Setting>
      <Setting term={intl.formatMessage(t("mail.domain.mtaSts"))}>
        {intl.formatMessage(t("mail.domain.stsMode"), { mode: s.mtaSts?.mode ?? "testing" })}
      </Setting>
      <Setting term={intl.formatMessage(t("mail.domain.tlsReports"))}>
        {s.tlsReports === "off" ? off : on}
      </Setting>
      <Setting term={intl.formatMessage(t("mail.domain.clientSetup"))}>
        {s.clientSetup === "off" ? off : on}
      </Setting>
      <Setting term={intl.formatMessage(t("mail.domain.webmail"))}>
        {s.webmail === "off"
          ? off
          : intl.formatMessage(t("mail.domain.webmailAt"), { host: `webmail.${s.name}` })}
      </Setting>
      <Setting term={intl.formatMessage(t("mail.domain.outbound"))}>
        {st?.outboundElsewhere ? (
          <>
            {st.outbound || intl.formatMessage(t("mail.domain.outboundRoute"))}
            <span className="block text-muted-foreground text-xs">
              {intl.formatMessage(t("mail.domain.outboundElsewhere"), {
                named: s.outboundAddress ?? "",
              })}
            </span>
          </>
        ) : (
          s.outboundAddress || intl.formatMessage(t("mail.domain.outboundDefault"))
        )}
      </Setting>
      <Setting term={intl.formatMessage(t("mail.domain.relay"))}>
        {s.relay?.host
          ? intl.formatMessage(t("mail.domain.relayVia"), { host: s.relay.host })
          : intl.formatMessage(t("mail.domain.relayServer"))}
      </Setting>
      <Setting term={intl.formatMessage(t("mail.domain.sendLimit"))}>
        {s.sendPerHour
          ? intl.formatMessage(t("mail.common.perHour"), { count: s.sendPerHour })
          : intl.formatMessage(t("mail.domain.sendLimitServer"))}
      </Setting>
      <Setting term={intl.formatMessage(t("mail.domain.quota"))}>
        {s.defaultQuotaMB
          ? f.bytes(s.defaultQuotaMB * 1024 * 1024, { binary: true })
          : intl.formatMessage(t("mail.common.noQuota"))}
      </Setting>
    </dl>
  );
}

/** The mailboxes and aliases at a domain. */
function DomainAddresses({ domain }: { domain: MailDomain }) {
  const intl = useIntl();
  const allowed = usePermission();
  const scope = domain.scope.id ? `account:${domain.scope.id}` : undefined;
  const mailboxes = useMailboxes(scope ? { scope } : {});
  const aliases = useAliases(scope ? { scope } : {});
  const name = domain.spec.name;
  const boxes = (mailboxes.data ?? []).filter((b) => domainOf(b.spec.address) === name);
  const forwards = (aliases.data ?? []).filter((a) => domainOf(a.spec.address) === name);
  return (
    <>
      <Section
        title={intl.formatMessage(t("mail.domain.mailboxes"))}
        actions={
          allowed(`${kinds.mailbox}.create`) ? (
            <Button asChild size="sm">
              <Link to="/mail/mailboxes/new" search={{ domain: domain.id }}>
                <Plus aria-hidden="true" />
                {intl.formatMessage(t("mail.mailboxes.add"))}
              </Link>
            </Button>
          ) : undefined
        }
      >
        {mailboxes.isPending ? (
          <ListSkeleton />
        ) : mailboxes.isError ? (
          <ErrorState
            title={intl.formatMessage(t("mail.mailboxes.loadFailed"))}
            error={mailboxes.error}
            onRetry={() => void mailboxes.refetch()}
          />
        ) : boxes.length === 0 ? (
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(t("mail.domain.noMailboxes"))}
          </p>
        ) : (
          <Table aria-label={intl.formatMessage(t("mail.domain.mailboxes"))}>
            <TableHeader>
              <TableRow>
                <TableHead>{intl.formatMessage(t("mail.mailboxes.column.address"))}</TableHead>
                <TableHead>{intl.formatMessage(t("mail.mailboxes.column.name"))}</TableHead>
                <TableHead>{intl.formatMessage(t("mail.mailboxes.column.usage"))}</TableHead>
                <TableHead>{intl.formatMessage(t("mail.common.state"))}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {boxes.map((b) => (
                <TableRow key={b.id}>
                  <TableCell>
                    <Link
                      to={`/mail/mailboxes/${b.id}`}
                      className="break-all rounded-sm font-medium text-primary underline-offset-4 hover:underline focus-visible:focus-ring"
                    >
                      {b.spec.address}
                    </Link>
                  </TableCell>
                  <TableCell>{b.spec.name ?? ""}</TableCell>
                  <TableCell>
                    <Usage used={b.status?.usedBytes ?? 0} quota={b.status?.quotaBytes ?? 0} />
                  </TableCell>
                  <TableCell>
                    <PhaseBadge phase={phaseOf(b)} />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </Section>
      <Section
        title={intl.formatMessage(t("mail.domain.aliases"))}
        actions={
          allowed(`${kinds.alias}.create`) ? (
            <Button asChild size="sm" variant="outline">
              <Link to="/mail/aliases/new" search={{ domain: domain.id }}>
                <Plus aria-hidden="true" />
                {intl.formatMessage(t("mail.aliases.add"))}
              </Link>
            </Button>
          ) : undefined
        }
      >
        {forwards.length === 0 ? (
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(t("mail.domain.noAliases"))}
          </p>
        ) : (
          <ul className="flex flex-col gap-1 text-sm">
            {forwards.map((a) => (
              <li key={a.id} className="break-all">
                {intl.formatMessage(t("mail.aliases.forwards"), {
                  address: a.spec.address,
                  destinations: (a.spec.destinations ?? []).join(", "),
                })}
              </li>
            ))}
          </ul>
        )}
      </Section>
    </>
  );
}

/** /mail/domains/<id>: a mail domain, its addresses, records and how its mail does. */
function DomainScreen() {
  const intl = useIntl();
  const { domainId } = useParams({ strict: false }) as { domainId: string };
  const domain = useDomain(domainId);
  const back = <BackLink to="/mail" label={intl.formatMessage(t("mail.common.backToMail"))} />;
  if (domain.isPending) {
    return (
      <div className="mx-auto flex max-w-6xl flex-col gap-6">
        {back}
        <ListSkeleton />
      </div>
    );
  }
  if (domain.isError) {
    return (
      <div className="mx-auto flex max-w-6xl flex-col gap-6">
        {back}
        <ErrorState
          headingLevel={1}
          title={intl.formatMessage(
            isMissing(domain.error) ? t("mail.domain.gone") : t("mail.domain.loadFailed"),
          )}
          error={domain.error}
          {...(isMissing(domain.error) ? {} : { onRetry: () => void domain.refetch() })}
        />
      </div>
    );
  }
  const d = domain.data;
  return (
    <ResourceScreen
      kind={kinds.domain}
      resource={d}
      title={d.spec.name}
      back={back}
      listPath="/mail"
      badges={
        d.spec.suspended ? (
          <Badge variant="warning">{intl.formatMessage(t("mail.common.suspended"))}</Badge>
        ) : undefined
      }
      tabs={[
        {
          value: "overview",
          title: intl.formatMessage(t("mail.domain.tab.overview")),
          content: (
            <>
              <Section title={intl.formatMessage(t("mail.domain.settings"))}>
                <DomainSettings domain={d} />
              </Section>
              <DomainAddresses domain={d} />
            </>
          ),
        },
        {
          value: "records",
          title: intl.formatMessage(t("mail.domain.tab.records")),
          content: (
            <Section
              title={intl.formatMessage(t("mail.records.title"))}
              description={intl.formatMessage(t("mail.records.description"))}
            >
              <RecordsTable records={d.status?.records ?? []} />
            </Section>
          ),
        },
        {
          value: "deliverability",
          title: intl.formatMessage(t("mail.domain.tab.deliverability")),
          content: <Checklist domain={d.id} />,
        },
        {
          value: "reports",
          title: intl.formatMessage(t("mail.domain.tab.reports")),
          content: <ReportsView domain={d.id} />,
        },
        {
          value: "trace",
          title: intl.formatMessage(t("mail.domain.tab.trace")),
          content: <TraceView domain={d.id} />,
        },
      ]}
    />
  );
}

export default withMessages(DomainScreen);
