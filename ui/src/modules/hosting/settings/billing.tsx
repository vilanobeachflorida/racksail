import { Link } from "@tanstack/react-router";
import { Plus, Receipt } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { PhaseBadge } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useFormat } from "@/lib/format";
import { useBillingConnections } from "../api";
import { Section } from "../components";
import { m } from "../ids";

/**
 * How billing systems work with the server's hosting: the connections
 * that billing add-ons make, which are told what happens to accounts,
 * and the provisioning API and signed webhooks that billing systems such
 * as FOSSBilling use to open, change and close accounts.
 */
export default function BillingSettings() {
  const intl = useIntl();
  const t = intl.formatMessage;
  const f = useFormat();
  const can = usePermission();
  const connections = useBillingConnections();
  return (
    <div className="flex flex-col gap-6">
      <Section
        title={t(m("hosting.billing.connections"))}
        description={t(m("hosting.billing.connectionsHelp"))}
        actions={
          can("hosting.billing.create") ? (
            <Button asChild size="sm" variant="outline">
              <Link to="/hosting/billing-connections/new">
                <Plus aria-hidden="true" />
                {t(m("hosting.billing.add"))}
              </Link>
            </Button>
          ) : null
        }
      >
        {connections.isPending ? (
          <Skeleton className="h-24" />
        ) : connections.isError ? (
          <ErrorState
            title={t(m("hosting.billing.failed"))}
            error={connections.error}
            onRetry={() => void connections.refetch()}
          />
        ) : (connections.data ?? []).length === 0 ? (
          <EmptyState
            icon={Receipt}
            title={t(m("hosting.billing.empty"))}
            description={t(m("hosting.billing.emptyHelp"))}
          />
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{t(m("hosting.billing.provider"))}</TableHead>
                <TableHead>{t(m("hosting.billing.status"))}</TableHead>
                <TableHead>{t(m("hosting.billing.told"))}</TableHead>
                <TableHead>{t(m("hosting.billing.lastSent"))}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {(connections.data ?? []).map((b) => (
                <TableRow key={b.id}>
                  <TableCell>
                    <Link
                      to={`/hosting/billing-connections/${b.id}`}
                      className="font-medium underline-offset-4 hover:underline"
                    >
                      {b.spec.provider}
                    </Link>
                    {b.spec.disabled ? (
                      <span className="ms-2 text-muted-foreground text-xs">
                        {t(m("hosting.billing.disabled"))}
                      </span>
                    ) : null}
                  </TableCell>
                  <TableCell>
                    <PhaseBadge phase={b.status?.phase ?? "pending"} />
                    {b.status?.lastError ? (
                      // What the billing system answered is its own, so
                      // it stays out of the sentence, for whoever needs it.
                      <p
                        className="mt-1 max-w-sm text-muted-foreground text-xs"
                        title={b.status.lastError}
                      >
                        {t(m("hosting.billing.lastFailed"))}
                      </p>
                    ) : null}
                  </TableCell>
                  <TableCell className="tabular-nums">
                    {t(m("hosting.billing.counts"), {
                      sent: b.status?.sent ?? 0,
                      pending: b.status?.pending ?? 0,
                      failed: b.status?.failed ?? 0,
                    })}
                  </TableCell>
                  <TableCell>
                    {b.status?.lastSent ? f.dateTime(new Date(b.status.lastSent)) : f.none}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </Section>
      <Section
        title={t(m("hosting.billing.provisioning"))}
        description={t(m("hosting.billing.provisioningHelp"))}
      >
        {/* Each call with what it does, as terms and their meaning, so no
            punctuation outside the catalogs joins the two. */}
        <dl className="flex flex-col gap-2 text-sm">
          <div className="flex flex-wrap items-baseline gap-x-2">
            <dt>
              <code translate="no" className="font-mono text-xs">
                POST /api/v1/hosting/provisioning/accounts
              </code>
            </dt>
            <dd className="text-muted-foreground">{t(m("hosting.billing.apiOpen"))}</dd>
          </div>
          <div className="flex flex-wrap items-baseline gap-x-2">
            <dt>
              <code translate="no" className="font-mono text-xs">
                GET /api/v1/hosting/provisioning/accounts/{"{ref}"}
              </code>
            </dt>
            <dd className="text-muted-foreground">{t(m("hosting.billing.apiGet"))}</dd>
          </div>
          <div className="flex flex-wrap items-baseline gap-x-2">
            <dt>
              <code translate="no" className="font-mono text-xs">
                POST /api/v1/hosting/provisioning/accounts/{"{ref}"}
              </code>
            </dt>
            <dd className="text-muted-foreground">{t(m("hosting.billing.apiChange"))}</dd>
          </div>
        </dl>
        <Alert tone="info">{t(m("hosting.billing.fossbilling"))}</Alert>
        <p className="text-sm">
          {t(m("hosting.billing.webhooks"))}{" "}
          <Link to="/core/webhooks" className="font-medium underline-offset-4 hover:underline">
            {t(m("hosting.billing.openWebhooks"))}
          </Link>
        </p>
      </Section>
    </div>
  );
}
