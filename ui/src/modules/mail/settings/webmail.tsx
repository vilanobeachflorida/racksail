import { ExternalLink, Globe, Trash2 } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import type { Resource } from "@/app/screens/resources/kinds";
import { PhaseBadge } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { kinds } from "../api";
import { useServer, useWebmail } from "../hooks";
import { withMessages } from "../i18n";
import { t } from "../messages";
import { ListSkeleton, phaseOf, Section, useMailActions } from "../parts";
import { SettingsForm } from "../settings-form";

/**
 * Settings → Webmail: Roundcube as a site the mail module keeps, with the
 * panel's sign-in opening a mailbox in it and the panel's colors.
 */
function WebmailSettings() {
  const intl = useIntl();
  const allowed = usePermission();
  const webmail = useWebmail();
  const server = useServer();
  const actions = useMailActions();
  if (webmail.isPending || server.isPending) {
    return <ListSkeleton />;
  }
  if (webmail.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(t("mail.webmail.loadFailed"))}
        error={webmail.error}
        onRetry={() => void webmail.refetch()}
      />
    );
  }
  const w = webmail.data;
  return (
    <div className="mx-auto flex max-w-3xl flex-col gap-6">
      <div className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(t("mail.webmail.title"))}</h1>
        <p className="text-muted-foreground">{intl.formatMessage(t("mail.webmail.description"))}</p>
      </div>
      {!w ? (
        <>
          <EmptyState
            icon={Globe}
            title={intl.formatMessage(t("mail.webmail.notSetUp"))}
            description={intl.formatMessage(
              server.data ? t("mail.webmail.notSetUpHelp") : t("mail.webmail.needsServer"),
            )}
          />
          {allowed(`${kinds.webmail}.create`) && server.data ? (
            <Section title={intl.formatMessage(t("mail.webmail.setUp"))}>
              <SettingsForm
                kind={kinds.webmail}
                title={intl.formatMessage(t("mail.webmail.reviewCreate"))}
                submitLabel={intl.formatMessage(t("mail.webmail.setUp"))}
              />
            </Section>
          ) : null}
        </>
      ) : (
        <>
          <Section
            title={intl.formatMessage(t("mail.webmail.state"))}
            actions={
              allowed(`${kinds.webmail}.delete`) ? (
                <Button
                  variant="outline"
                  size="sm"
                  onClick={() => actions.launch(kinds.webmail, w as unknown as Resource)}
                >
                  <Trash2 aria-hidden="true" />
                  {intl.formatMessage(t("mail.webmail.remove"))}
                </Button>
              ) : undefined
            }
          >
            <PhaseBadge phase={phaseOf(w)} />
            <div className="flex flex-col gap-1">
              <p className="font-medium text-sm">{intl.formatMessage(t("mail.webmail.urls"))}</p>
              <ul className="flex flex-col gap-1 text-sm">
                {(w.status?.urls ?? []).map((u) => (
                  <li key={u}>
                    <a
                      href={u}
                      target="_blank"
                      rel="noreferrer"
                      className="inline-flex items-center gap-1 break-all rounded-sm text-primary underline-offset-4 hover:underline focus-visible:focus-ring"
                    >
                      {u}
                      <ExternalLink className="size-3" aria-hidden="true" />
                    </a>
                  </li>
                ))}
              </ul>
            </div>
          </Section>
          <Section title={intl.formatMessage(t("mail.webmail.settings"))}>
            {allowed(`${kinds.webmail}.update`) ? (
              <SettingsForm
                kind={kinds.webmail}
                resource={w as unknown as Resource}
                title={intl.formatMessage(t("mail.webmail.reviewUpdate"))}
              />
            ) : (
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(t("mail.server.readOnly"))}
              </p>
            )}
          </Section>
        </>
      )}
      {actions.dialog}
    </div>
  );
}

export default withMessages(WebmailSettings);
