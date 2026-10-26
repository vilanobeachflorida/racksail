import { Link } from "@tanstack/react-router";
import { Plus } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { PhaseBadge } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import type { ResourceContext } from "@/modules/types";
import { domainOf, kinds } from "../api";
import { useDomains, useMailboxes } from "../hooks";
import { withMessages } from "../i18n";
import { t } from "../messages";
import { phaseOf, Usage } from "../parts";

/** An account's mail, on the account's screen: its domains and their mailboxes. */
function AccountMail({ resource }: ResourceContext) {
  const intl = useIntl();
  const allowed = usePermission();
  const scope = `account:${resource.id}`;
  const domains = useDomains({ scope });
  const mailboxes = useMailboxes({ scope });
  if (domains.isPending || mailboxes.isPending) {
    return <Skeleton className="h-32 w-full" />;
  }
  if (domains.isError || mailboxes.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(t("mail.account.loadFailed"))}
        error={domains.error ?? mailboxes.error}
        onRetry={() => {
          void domains.refetch();
          void mailboxes.refetch();
        }}
      />
    );
  }
  const list = domains.data ?? [];
  const boxes = mailboxes.data ?? [];
  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="text-sm">
          {intl.formatMessage(t("mail.account.summary"), {
            domains: list.length,
            mailboxes: boxes.length,
          })}
        </p>
        {allowed(`${kinds.domain}.create`) ? (
          <Button asChild size="sm">
            <Link to="/mail/domains/new" search={{ account: resource.id }}>
              <Plus aria-hidden="true" />
              {intl.formatMessage(t("mail.domains.add"))}
            </Link>
          </Button>
        ) : null}
      </div>
      {list.length === 0 ? null : (
        <ul className="flex flex-col divide-y divide-border rounded-lg border border-border bg-card">
          {list.map((d) => (
            <li key={d.id} className="flex flex-col gap-2 p-4">
              <span className="flex flex-wrap items-center gap-3">
                <Link
                  to={`/mail/domains/${d.id}`}
                  className="rounded-sm font-medium text-primary underline-offset-4 hover:underline focus-visible:focus-ring"
                >
                  {d.spec.name}
                </Link>
                <PhaseBadge phase={phaseOf(d)} />
              </span>
              <ul className="flex flex-col gap-1">
                {boxes
                  .filter((b) => domainOf(b.spec.address) === d.spec.name)
                  .map((b) => (
                    <li key={b.id} className="flex flex-wrap items-center justify-between gap-3">
                      <Link
                        to={`/mail/mailboxes/${b.id}`}
                        className="break-all rounded-sm text-sm underline-offset-4 hover:underline focus-visible:focus-ring"
                      >
                        {b.spec.address}
                      </Link>
                      <Usage used={b.status?.usedBytes ?? 0} quota={b.status?.quotaBytes ?? 0} />
                    </li>
                  ))}
              </ul>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

export default withMessages(AccountMail);
