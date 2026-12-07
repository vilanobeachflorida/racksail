import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Plus } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState, StatusDot } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { getQueue, kinds } from "../api";
import { useDomains, useMailboxes, useServer } from "../hooks";
import { MailMessages } from "../i18n";
import { m, t } from "../messages";

function MailCardBody() {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const domains = useDomains();
  const mailboxes = useMailboxes();
  const server = useServer();
  const admin = allowed(`${kinds.server}.read`);
  const queue = useQuery({
    queryKey: ["mail", "queue"],
    queryFn: () => getQueue(api),
    enabled: admin && Boolean(server.data),
  });
  if (domains.isPending || mailboxes.isPending) {
    return <Skeleton className="h-24 w-full" />;
  }
  if (domains.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(t("mail.card.loadFailed"))}
        error={domains.error}
        onRetry={() => void domains.refetch()}
      />
    );
  }
  const waiting = (queue.data ?? []).filter((m) => m.queue === "deferred").length;
  const held = (queue.data ?? []).filter((m) => m.queue === "hold").length;
  const count = (domains.data ?? []).length;
  return (
    <div className="flex flex-col gap-3">
      <p className="text-sm">
        {intl.formatMessage(t("mail.card.counts"), {
          domains: count,
          mailboxes: (mailboxes.data ?? []).length,
        })}
      </p>
      {count === 0 && allowed(`${kinds.domain}.create`) ? (
        <Button asChild size="sm" variant="outline" className="self-start">
          <Link to="/mail/domains/new">
            <Plus aria-hidden="true" />
            {intl.formatMessage(t("mail.domains.add"))}
          </Link>
        </Button>
      ) : null}
      {admin && server.data && queue.data ? (
        <ul className="flex flex-col gap-1">
          <li>
            <StatusDot
              status={waiting > 0 ? "warning" : "ok"}
              label={intl.formatMessage(t("mail.card.waiting"), { count: waiting })}
            />
          </li>
          <li>
            <StatusDot
              status={held > 0 ? "warning" : "ok"}
              label={intl.formatMessage(t("mail.card.held"), { count: held })}
            />
          </li>
        </ul>
      ) : null}
    </div>
  );
}

/** The home screen's mail card: how many domains and mailboxes, and what waits in the queue. */
export default function MailCard() {
  const intl = useIntl();
  return (
    <Card className="h-full">
      <CardHeader>
        <CardTitle>{intl.formatMessage(m("mail.cards.mail"))}</CardTitle>
      </CardHeader>
      <CardContent>
        <MailMessages fallback={<Skeleton className="h-24 w-full" />}>
          <MailCardBody />
        </MailMessages>
      </CardContent>
      <CardFooter>
        <Link
          to="/mail"
          className="rounded-sm text-primary text-sm underline-offset-4 hover:underline focus-visible:focus-ring"
        >
          {intl.formatMessage(m("mail.cards.open"))}
        </Link>
      </CardFooter>
    </Card>
  );
}
