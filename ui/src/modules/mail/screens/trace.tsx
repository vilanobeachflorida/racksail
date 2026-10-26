import { useNavigate, useSearch } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { ErrorState } from "@/design/components/ui/states";
import { kinds } from "../api";
import { useDomains } from "../hooks";
import { withMessages } from "../i18n";
import { t } from "../messages";
import { DomainSelect, everyDomain, ListSkeleton, MailPage, NoDomains } from "../parts";
import { TraceView } from "../trace";

/**
 * /mail/trace: "where did my email go?" The whole server's logs for those
 * who manage the mail server, a domain's for everyone else.
 */
function Trace() {
  const intl = useIntl();
  const navigate = useNavigate();
  const allowed = usePermission();
  const search = useSearch({ strict: false }) as { domain?: unknown; q?: unknown };
  const domains = useDomains();
  const list = domains.data ?? [];
  const server = allowed(`${kinds.server}.read`);
  const asked = typeof search.domain === "string" ? search.domain : "";
  const q = typeof search.q === "string" ? search.q : "";
  const domain = list.find((d) => d.id === asked) ?? (server ? undefined : list[0]);
  return (
    <MailPage
      title={intl.formatMessage(t("mail.trace.title"))}
      description={intl.formatMessage(t("mail.trace.description"))}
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
      ) : list.length === 0 ? (
        <NoDomains />
      ) : (
        <>
          <DomainSelect
            domains={list}
            value={domain?.id ?? everyDomain}
            label={intl.formatMessage(t("mail.trace.domain"))}
            {...(server ? { allLabel: intl.formatMessage(t("mail.trace.everyDomain")) } : {})}
            onChange={(id) =>
              void navigate({
                to: "/mail/trace",
                search: id === everyDomain ? {} : { domain: id },
              })
            }
          />
          <TraceView
            key={domain?.id ?? everyDomain}
            {...(domain ? { domain: domain.id } : {})}
            initial={q}
          />
        </>
      )}
    </MailPage>
  );
}

export default withMessages(Trace);
