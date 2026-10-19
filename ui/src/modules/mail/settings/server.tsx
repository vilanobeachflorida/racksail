import { Link } from "@tanstack/react-router";
import { Plus, Send } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import type { Resource } from "@/app/screens/resources/kinds";
import { PhaseBadge } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Badge } from "@/design/components/ui/display";
import { EmptyState, ErrorState, StatusDot } from "@/design/components/ui/states";
import { useFormat } from "@/lib/format";
import { kinds } from "../api";
import { useServer } from "../hooks";
import { withMessages } from "../i18n";
import { t } from "../messages";
import { ListSkeleton, phaseOf, Section, useMailActions } from "../parts";
import { SettingsForm } from "../settings-form";

/**
 * Settings → Mail server: the mail hostname and its certificate, the relay
 * outgoing mail goes through, how much may go out, spam filtering and the
 * protocols mail apps reach the server with.
 */
function ServerSettings() {
  const intl = useIntl();
  const f = useFormat();
  const allowed = usePermission();
  const server = useServer();
  const actions = useMailActions();
  if (server.isPending) {
    return <ListSkeleton />;
  }
  if (server.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(t("mail.server.loadFailed"))}
        error={server.error}
        onRetry={() => void server.refetch()}
      />
    );
  }
  const srv = server.data;
  if (!srv) {
    return (
      <div className="mx-auto max-w-3xl">
        <EmptyState
          title={intl.formatMessage(t("mail.server.notSetUp"))}
          description={intl.formatMessage(t("mail.server.notSetUpHelp"))}
          action={
            allowed(`${kinds.domain}.create`) ? (
              <Button asChild>
                <Link to="/mail/domains/new">
                  <Plus aria-hidden="true" />
                  {intl.formatMessage(t("mail.domains.add"))}
                </Link>
              </Button>
            ) : undefined
          }
        />
      </div>
    );
  }
  const st = srv.status;
  const cert = st?.certificate;
  return (
    <div className="mx-auto flex max-w-3xl flex-col gap-6">
      <div className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(t("mail.server.title"))}</h1>
        <p className="text-muted-foreground">{intl.formatMessage(t("mail.server.description"))}</p>
      </div>
      <Section
        title={intl.formatMessage(t("mail.server.state"))}
        actions={
          allowed(`${kinds.server}.send_test`) ? (
            <Button
              variant="outline"
              size="sm"
              onClick={() => actions.launch(kinds.server, srv as unknown as Resource, "send_test")}
            >
              <Send aria-hidden="true" />
              {intl.formatMessage(t("mail.server.sendTest"))}
            </Button>
          ) : undefined
        }
      >
        <dl className="grid gap-x-4 gap-y-2 text-sm sm:grid-cols-[14rem_1fr]">
          <dt className="text-muted-foreground">{intl.formatMessage(t("mail.common.state"))}</dt>
          <dd>
            <PhaseBadge phase={phaseOf(srv)} />
          </dd>
          <dt className="text-muted-foreground">{intl.formatMessage(t("mail.server.hostname"))}</dt>
          <dd className="break-all font-mono text-xs">{st?.hostname ?? srv.spec.hostname ?? ""}</dd>
          <dt className="text-muted-foreground">
            {intl.formatMessage(t("mail.server.certificate"))}
          </dt>
          <dd className="flex flex-col gap-0.5">
            {cert?.trusted ? (
              <span>
                {intl.formatMessage(t("mail.server.trusted"), {
                  date: cert.notAfter ? f.date(new Date(cert.notAfter)) : "",
                })}
              </span>
            ) : (
              <Badge variant="warning">{intl.formatMessage(t("mail.server.selfSigned"))}</Badge>
            )}
            {cert?.error ? (
              <span className="text-muted-foreground text-xs">{cert.error}</span>
            ) : null}
          </dd>
          <dt className="text-muted-foreground">{intl.formatMessage(t("mail.server.relay"))}</dt>
          <dd>
            {srv.spec.relay?.host
              ? intl.formatMessage(t("mail.server.viaRelay"), { host: srv.spec.relay.host })
              : intl.formatMessage(t("mail.server.direct"))}
          </dd>
          <dt className="text-muted-foreground">{intl.formatMessage(t("mail.server.services"))}</dt>
          <dd>
            <ul className="flex flex-col gap-1">
              {(st?.services ?? []).map((s) => (
                <li key={s.unit}>
                  <StatusDot
                    status={s.active === "active" ? "ok" : s.active === "failed" ? "error" : "off"}
                    label={intl.formatMessage(t("mail.server.service"), {
                      unit: s.unit,
                      state: s.active,
                    })}
                  />
                </li>
              ))}
            </ul>
          </dd>
        </dl>
      </Section>
      <Section title={intl.formatMessage(t("mail.server.settings"))}>
        {allowed(`${kinds.server}.update`) ? (
          <SettingsForm
            kind={kinds.server}
            resource={srv as unknown as Resource}
            title={intl.formatMessage(t("mail.server.review"))}
          />
        ) : (
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(t("mail.server.readOnly"))}
          </p>
        )}
      </Section>
      {actions.dialog}
    </div>
  );
}

export default withMessages(ServerSettings);
