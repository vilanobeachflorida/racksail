import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { Pencil, Trash2 } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import { useChangeFlow } from "@/app/screens/changes/flow";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState, StatusDot } from "@/design/components/ui/states";
import { joinDetails } from "@/design/words";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { useFormat } from "@/lib/format";
import {
  customerState,
  removeReseller,
  useAccounts,
  useCustomers,
  usePlans,
  useReseller,
} from "../api";
import { ChangeDialog } from "../change-dialog";
import { CustomerLink, Fact, Section, StateBadge, UsageList, useServerAdmin } from "../components";
import { m } from "../ids";
import { PlanHighlights } from "./plans";

/**
 * One reseller: what its customers use of its allocation, its plans and
 * customers, and its brand: the panel under its host name, its name
 * servers with where their records are, and its addresses.
 */
export default function ResellerScreen() {
  const intl = useIntl();
  const t = intl.formatMessage;
  const f = useFormat();
  const can = usePermission();
  // Only the server's admins remove resellers; a reseller's own people
  // hold its permissions too, and would be refused.
  const admin = useServerAdmin();
  const { resellerId } = useParams({ strict: false }) as { resellerId: string };
  const reseller = useReseller(resellerId);
  const plans = usePlans(`reseller:${resellerId}`);
  const customers = useCustomers();
  const accounts = useAccounts();
  const api = useApi();
  const navigate = useNavigate();
  const [removing, setRemoving] = useState(false);
  // Removing a reseller takes everything it has along, so the preview
  // lists all of it first.
  const removal = useChangeFlow({ onApplied: () => void navigate({ to: "/hosting/resellers" }) });
  usePageTitle(reseller.data?.spec.name);
  if (reseller.isPending) {
    return <Skeleton className="h-96" />;
  }
  if (reseller.isError || !reseller.data) {
    return (
      <ErrorState
        headingLevel={1}
        title={t(m("hosting.reseller.failed"))}
        error={reseller.error}
        onRetry={() => void reseller.refetch()}
      />
    );
  }
  const r = reseller.data;
  const st = r.status;
  const theirs = (customers.data ?? []).filter(
    (c) => accounts.data?.get(c.scope.id ?? "")?.spec.reseller === r.id,
  );
  return (
    <div className="flex flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex flex-col gap-1">
          <h1 className="font-semibold text-2xl">{r.spec.name}</h1>
          <p className="text-muted-foreground text-sm">
            {r.spec.allocation?.accounts
              ? t(m("hosting.resellers.accountsOf"), {
                  count: st?.accounts ?? 0,
                  limit: r.spec.allocation.accounts,
                })
              : t(m("hosting.reseller.accountsCount"), { count: st?.accounts ?? 0 })}
          </p>
        </div>
        <div className="flex flex-wrap gap-2">
          {admin ? (
            <Button
              variant="outline"
              disabled={(st?.accounts ?? 0) > 0}
              title={
                (st?.accounts ?? 0) > 0 ? t(m("hosting.reseller.removeHasAccounts")) : undefined
              }
              onClick={() => {
                setRemoving(true);
                removal
                  .preview({
                    send: async (options) =>
                      (await removeReseller(api, r.id, options)) as unknown as ChangeSet,
                  })
                  .catch(() => {});
              }}
            >
              <Trash2 aria-hidden="true" />
              {t(m("hosting.reseller.remove"))}
            </Button>
          ) : null}
          {can("hosting.reseller.update") ? (
            <Button asChild variant="outline">
              <Link to={`/hosting/resellers/${r.id}/edit`}>
                <Pencil aria-hidden="true" />
                {t(m("hosting.reseller.edit"))}
              </Link>
            </Button>
          ) : null}
        </div>
      </header>
      {st?.phase === "degraded" ? (
        <Alert tone="warning">
          {st.panel?.reason
            ? t(m("hosting.reseller.panelReason"), { reason: st.panel.reason })
            : t(m("hosting.reseller.degraded"))}
        </Alert>
      ) : null}
      <div className="grid gap-6 lg:grid-cols-3">
        <div className="flex flex-col gap-6 lg:col-span-2">
          <Section
            title={t(m("hosting.reseller.allocationUse"))}
            description={t(m("hosting.reseller.allocationUseHelp"))}
          >
            {(st?.allocated ?? []).length === 0 ? (
              <p className="text-muted-foreground text-sm">
                {t(m("hosting.reseller.noAllocation"))}
              </p>
            ) : (
              <UsageList lines={st?.allocated ?? []} />
            )}
          </Section>
          <Section
            title={t(m("hosting.reseller.usage"))}
            {...(st?.usageAt
              ? {
                  description: t(m("hosting.reseller.usageHelp"), {
                    when: f.relative(new Date(st.usageAt)),
                  }),
                }
              : {})}
          >
            <UsageList lines={st?.usage ?? []} />
          </Section>
          <Section title={t(m("hosting.reseller.plans"))}>
            {(plans.data ?? []).length === 0 ? (
              <p className="text-muted-foreground text-sm">{t(m("hosting.reseller.noPlans"))}</p>
            ) : (
              <ul className="flex flex-col gap-2">
                {(plans.data ?? []).map((p) => (
                  <li key={p.id} className="flex flex-wrap items-baseline justify-between gap-3">
                    <Link
                      className="font-medium underline-offset-4 hover:underline"
                      to={`/hosting/plans/${p.id}`}
                    >
                      {p.spec.name}
                    </Link>
                    <PlanHighlights plan={p} />
                  </li>
                ))}
              </ul>
            )}
          </Section>
          <Section title={t(m("hosting.reseller.customers"))}>
            {theirs.length === 0 ? (
              <p className="text-muted-foreground text-sm">
                {t(m("hosting.reseller.noCustomers"))}
              </p>
            ) : (
              <ul className="flex flex-col gap-2">
                {theirs.map((c) => (
                  <li key={c.id} className="flex items-center justify-between gap-3">
                    <CustomerLink id={c.id}>
                      {accounts.data?.get(c.scope.id ?? "")?.spec.name ?? c.scope.id}
                    </CustomerLink>
                    <StateBadge state={customerState(c)} />
                  </li>
                ))}
              </ul>
            )}
          </Section>
        </div>
        <div className="flex flex-col gap-6">
          <Section title={t(m("hosting.reseller.brand"))}>
            <dl className="flex flex-col gap-3">
              <Fact label={t(m("hosting.reseller.panelHostname"))}>
                {r.spec.branding?.panelHostname ? (
                  <span className="flex flex-col gap-1">
                    <span className="font-mono text-xs">{r.spec.branding.panelHostname}</span>
                    <StatusDot
                      status={st?.panel?.routed ? "ok" : "warning"}
                      label={
                        st?.panel?.routed
                          ? t(m("hosting.reseller.routed"))
                          : t(m("hosting.reseller.panelReason"), {
                              reason: st?.panel?.reason ?? "pending",
                            })
                      }
                    />
                  </span>
                ) : (
                  t(m("hosting.reseller.panelNone"))
                )}
              </Fact>
              <Fact label={t(m("hosting.reseller.support"))}>
                {joinDetails(intl, [r.spec.branding?.supportEmail, r.spec.branding?.supportUrl]) ||
                  f.none}
              </Fact>
              <Fact label={t(m("hosting.reseller.theme"))}>
                {t(m("hosting.reseller.themeHelp"))}
              </Fact>
            </dl>
          </Section>
          <Section
            title={t(m("hosting.reseller.nameservers"))}
            description={t(m("hosting.reseller.glueHelp"))}
          >
            {(st?.nameservers ?? []).length === 0 ? (
              <p className="text-muted-foreground text-sm">
                {t(m("hosting.reseller.noNameservers"))}
              </p>
            ) : (
              <ul className="flex flex-col gap-3">
                {(st?.nameservers ?? []).map((ns) => (
                  <li key={ns.name} className="flex flex-col gap-0.5">
                    <span className="font-mono text-sm">{ns.name}</span>
                    <span className="text-muted-foreground text-xs">
                      {(ns.addresses ?? []).length === 0
                        ? t(m("hosting.reseller.noNameserverAddresses"))
                        : ns.zone
                          ? t(m("hosting.reseller.inZone"), {
                              zone: ns.zone,
                              addresses: (ns.addresses ?? []).join(", "),
                            })
                          : t(m("hosting.reseller.atRegistrar"), {
                              addresses: (ns.addresses ?? []).join(", "),
                            })}
                    </span>
                  </li>
                ))}
              </ul>
            )}
          </Section>
          <Section title={t(m("hosting.reseller.addresses"))}>
            <p className="text-sm">
              {(st?.addresses ?? []).join(", ") || t(m("hosting.reseller.noAddresses"))}
            </p>
          </Section>
        </div>
      </div>
      <ChangeDialog
        open={removing}
        onOpenChange={setRemoving}
        title={t(m("hosting.reseller.removeTitle"), { name: r.spec.name })}
        flow={removal}
      />
    </div>
  );
}
