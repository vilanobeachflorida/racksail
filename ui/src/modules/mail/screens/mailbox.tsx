import { useParams } from "@tanstack/react-router";
import { ExternalLink } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { isMissing } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { Badge } from "@/design/components/ui/display";
import { ErrorState } from "@/design/components/ui/states";
import { toast } from "@/design/components/ui/toaster";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { appleProfile, kinds, openWebmail, postToWebmail, saveBlob } from "../api";
import { ResourceScreen } from "../detail";
import { FiltersView } from "../filters";
import { useMailbox, useWebmail } from "../hooks";
import { withMessages } from "../i18n";
import {
  AppPasswords,
  Imports,
  MailApps,
  MailboxOverview,
  MailboxReply,
  SieveScripts,
} from "../mailbox-tabs";
import { t } from "../messages";
import { BackLink, ListSkeleton } from "../parts";
import { QuarantineView } from "../quarantine";

/** /mail/mailboxes/<id>: a mailbox, what it keeps and everything that sorts its mail. */
function MailboxScreen() {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const { mailboxId } = useParams({ strict: false }) as { mailboxId: string };
  const mailbox = useMailbox(mailboxId);
  const webmail = useWebmail();
  const [opening, setOpening] = useState(false);
  const back = (
    <BackLink to="/mail/mailboxes" label={intl.formatMessage(t("mail.common.backToMailboxes"))} />
  );
  if (mailbox.isPending) {
    return (
      <div className="mx-auto flex max-w-6xl flex-col gap-6">
        {back}
        <ListSkeleton />
      </div>
    );
  }
  if (mailbox.isError) {
    return (
      <div className="mx-auto flex max-w-6xl flex-col gap-6">
        {back}
        <ErrorState
          headingLevel={1}
          title={intl.formatMessage(
            isMissing(mailbox.error) ? t("mail.mailbox.gone") : t("mail.mailbox.loadFailed"),
          )}
          error={mailbox.error}
          {...(isMissing(mailbox.error) ? {} : { onRetry: () => void mailbox.refetch() })}
        />
      </div>
    );
  }
  const b = mailbox.data;
  const open = async () => {
    setOpening(true);
    try {
      postToWebmail(await openWebmail(api, b.id));
    } catch (error) {
      toast.error(errorMessage(intl, error));
    } finally {
      setOpening(false);
    }
  };
  const profile = async () => {
    try {
      saveBlob(
        await appleProfile(api, b.id),
        `${b.spec.address.replace("@", "-at-")}.mobileconfig`,
      );
    } catch (error) {
      toast.error(errorMessage(intl, error));
    }
  };
  // Webmail opens for those who may change the mailbox, since it signs
  // them in as its owner.
  const mayOpen = allowed(`${kinds.mailbox}.update`) && (webmail.data ?? null) !== null;
  return (
    <ResourceScreen
      kind={kinds.mailbox}
      resource={b}
      title={b.spec.address}
      {...(b.spec.name ? { subtitle: b.spec.name } : {})}
      back={back}
      listPath="/mail/mailboxes"
      hidden={["release_quarantined", "delete_quarantined", "learn"]}
      badges={
        b.spec.suspended ? (
          <Badge variant="warning">{intl.formatMessage(t("mail.common.suspended"))}</Badge>
        ) : undefined
      }
      primary={
        mayOpen ? (
          <Button onClick={() => void open()} busy={opening}>
            <ExternalLink aria-hidden="true" />
            {intl.formatMessage(t("mail.setup.webmail"))}
          </Button>
        ) : undefined
      }
      menu={[
        {
          key: "profile",
          label: intl.formatMessage(t("mail.setup.profile")),
          onSelect: () => void profile(),
        },
      ]}
      tabs={[
        {
          value: "overview",
          title: intl.formatMessage(t("mail.mailbox.tab.overview")),
          content: <MailboxOverview mailbox={b} />,
        },
        {
          value: "quarantine",
          title: intl.formatMessage(t("mail.mailbox.tab.quarantine")),
          content: <QuarantineView held={{ mailbox: b }} />,
        },
        {
          value: "filters",
          title: intl.formatMessage(t("mail.mailbox.tab.filters")),
          content: <FiltersView mailbox={b} />,
        },
        {
          value: "reply",
          title: intl.formatMessage(t("mail.mailbox.tab.reply")),
          content: <MailboxReply mailbox={b} />,
        },
        {
          value: "apps",
          title: intl.formatMessage(t("mail.mailbox.tab.apps")),
          content: <AppPasswords mailbox={b} />,
        },
        {
          value: "setup",
          title: intl.formatMessage(t("mail.mailbox.tab.setup")),
          content: <MailApps mailbox={b} />,
        },
        {
          value: "imports",
          title: intl.formatMessage(t("mail.mailbox.tab.imports")),
          content: <Imports mailbox={b} />,
        },
        {
          value: "sieve",
          title: intl.formatMessage(t("mail.mailbox.tab.sieve")),
          content: <SieveScripts mailbox={b} />,
        },
      ]}
    />
  );
}

export default withMessages(MailboxScreen);
