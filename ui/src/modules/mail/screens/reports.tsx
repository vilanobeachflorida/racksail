import { useNavigate, useSearch } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { ErrorState } from "@/design/components/ui/states";
import { useDomains } from "../hooks";
import { withMessages } from "../i18n";
import { t } from "../messages";
import { DomainSelect, ListSkeleton, MailPage, NoDomains } from "../parts";
import { ReportsView } from "../reports";

/** /mail/reports: the DMARC and TLS reports receivers sent about a domain. */
function Reports() {
  const intl = useIntl();
  const navigate = useNavigate();
  const search = useSearch({ strict: false }) as { domain?: unknown };
  const domains = useDomains();
  const list = domains.data ?? [];
  const asked = typeof search.domain === "string" ? search.domain : "";
  const domain = list.find((d) => d.id === asked) ?? list[0];
  return (
    <MailPage
      title={intl.formatMessage(t("mail.reports.title"))}
      description={intl.formatMessage(t("mail.reports.description"))}
      back={{ to: "/mail", label: intl.formatMessage(t("mail.common.backToMail")) }}
    >
      {domains.isPending ? (
        <ListSkeleton />
      ) : domains.isError ? (
        <ErrorState
          title={intl.formatMessage(t("mail.domains.loadFailed"))}
          error={domains.error}
          onRetry={() => void domains.refetch()}
        />
      ) : !domain ? (
        <NoDomains />
      ) : (
        <>
          <DomainSelect
            domains={list}
            value={domain.id}
            label={intl.formatMessage(t("mail.reports.domain"))}
            onChange={(id) => void navigate({ to: "/mail/reports", search: { domain: id } })}
          />
          <ReportsView key={domain.id} domain={domain.id} />
        </>
      )}
    </MailPage>
  );
}

export default withMessages(Reports);
