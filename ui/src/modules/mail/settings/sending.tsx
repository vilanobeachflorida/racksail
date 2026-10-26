import { Link } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { useServer } from "../hooks";
import { withMessages } from "../i18n";
import { t } from "../messages";

/**
 * The mail module's part of the notification settings: once the server's
 * own mail server is set up, the panel sends its mail through it whenever
 * no relay is set up above.
 */
function Sending() {
  const intl = useIntl();
  const server = useServer();
  if (server.isPending) {
    return null;
  }
  const srv = server.data;
  const hostname = srv?.status?.hostname ?? srv?.spec.hostname ?? "";
  const from = srv?.spec.platformSender || (hostname ? `racksail@${hostname}` : "");
  return (
    <div className="flex flex-col gap-2 text-sm">
      {srv ? (
        <p>{intl.formatMessage(t("mail.sending.from"), { address: from })}</p>
      ) : (
        <p className="text-muted-foreground">{intl.formatMessage(t("mail.sending.notSetUp"))}</p>
      )}
      <Link
        to="/settings/mail/server"
        className="self-start rounded-sm text-primary underline-offset-4 hover:underline focus-visible:focus-ring"
      >
        {intl.formatMessage(t("mail.sending.settings"))}
      </Link>
    </div>
  );
}

export default withMessages(Sending, null);
