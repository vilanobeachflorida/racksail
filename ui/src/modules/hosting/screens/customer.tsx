import { Link, useParams } from "@tanstack/react-router";
import { ChevronDown, Pause, Play, RotateCcw } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import { useResourceChanges } from "@/app/screens/resources/actions";
import type { Kind, KindAction, Resource } from "@/app/screens/resources/kinds";
import { When } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Alert, Badge } from "@/design/components/ui/display";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/design/components/ui/overlay";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { useFormat } from "@/lib/format";
import { type Customer, customerState, useAccounts, useCustomer, useUsage } from "../api";
import {
  Fact,
  formatAmount,
  Section,
  StateBadge,
  UsageList,
  useHostingKind,
  useMeterWords,
} from "../components";
import { m } from "../ids";
import { SuspendDialog } from "./suspend";

/** How many days of each meter's trend the screen shows. */
const trendDays = 30;

/** The customer's resources now: memory, CPU time and processes of its slice. */
function ResourcesNow({ account }: { account: string }) {
  const intl = useIntl();
  const f = useFormat();
  const usage = useUsage(account, trendDays);
  const r = usage.data?.resources;
  if (usage.isPending) {
    return <Skeleton className="h-16" />;
  }
  if (!r) {
    return null;
  }
  return (
    <dl className="grid grid-cols-2 gap-4 md:grid-cols-4">
      <Fact label={intl.formatMessage(m("hosting.resources.memory"))}>
        {f.bytes(r.memoryBytes, { binary: true })}
      </Fact>
      <Fact label={intl.formatMessage(m("hosting.resources.cpu"))}>{f.duration(r.cpuSeconds)}</Fact>
      <Fact label={intl.formatMessage(m("hosting.resources.processes"))}>
        {f.number(r.processes)}
      </Fact>
      <Fact label={intl.formatMessage(m("hosting.resources.io"))}>
        {intl.formatMessage(m("hosting.resources.ioValue"), {
          read: f.bytes(r.ioReadBytes, { binary: true }),
          written: f.bytes(r.ioWriteBytes, { binary: true }),
        })}
      </Fact>
    </dl>
  );
}

/** The action a customer's state makes the first thing to do. */
function primaryAction(c: Customer): string {
  switch (customerState(c)) {
    case "suspended":
      return "unsuspend";
    case "terminated":
      return "reinstate";
  }
  return "suspend";
}

function actionOf(kind: Kind | undefined, name: string): KindAction | undefined {
  return kind?.actions?.find((a) => a.name === name);
}

/**
 * One customer: where the account is in its life as a customer, what it
 * uses of its plan, and the actions that suspend, terminate, slow down or
 * write to it, each previewed before it happens.
 */
export default function CustomerScreen() {
  const intl = useIntl();
  const t = intl.formatMessage;
  const f = useFormat();
  const can = usePermission();
  const { customerId } = useParams({ strict: false }) as { customerId: string };
  const customer = useCustomer(customerId);
  const accounts = useAccounts();
  const kind = useHostingKind("hosting.customer");
  const changes = useResourceChanges();
  const meterWords = useMeterWords();
  const [suspending, setSuspending] = useState(false);
  const c = customer.data;
  const account = c ? accounts.data?.get(c.scope.id ?? "") : undefined;
  const usage = useUsage(c?.scope.id ?? "", trendDays, Boolean(c?.scope.id));
  usePageTitle(account?.spec.name);

  if (customer.isPending) {
    return <Skeleton className="h-64" />;
  }
  if (customer.isError || !c) {
    return (
      <ErrorState
        headingLevel={1}
        title={t(m("hosting.customer.failed"))}
        error={customer.error}
        onRetry={() => void customer.refetch()}
      />
    );
  }
  const state = customerState(c);
  const launch = (name: string) => {
    // Suspending asks why in the person's own words.
    if (name === "suspend") {
      setSuspending(true);
      return;
    }
    const action = actionOf(kind, name);
    if (kind && action) {
      changes.launch({ kind, resources: [c as unknown as Resource], action });
    }
  };
  const may = (name: string) =>
    can(`hosting.customer.${name}`) && actionOf(kind, name) !== undefined;
  const primary = primaryAction(c);
  const PrimaryIcon = primary === "suspend" ? Pause : primary === "unsuspend" ? Play : RotateCcw;
  const st = c.status;
  const limits = st?.limits ?? {};
  // An app without a host name shows the page at its port of the server.
  const suspendedAt = [
    ...(st?.hosts ?? []),
    ...(st?.ports ?? []).map((port) => `${window.location.hostname}:${port}`),
  ];

  return (
    <div className="flex flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex flex-col gap-2">
          <h1 className="font-semibold text-2xl">{account?.spec.name ?? c.scope.id ?? c.id}</h1>
          <div className="flex flex-wrap items-center gap-3 text-sm">
            <StateBadge state={state} />
            {st?.throttled ? (
              <Badge variant="outline">{t(m("hosting.customer.throttledBadge"))}</Badge>
            ) : null}
            <span className="text-muted-foreground">
              {t(m("hosting.customer.onPlan"), { plan: st?.plan?.name ?? c.spec.plan })}
            </span>
          </div>
        </div>
        <div className="flex flex-wrap gap-2">
          {may(primary) ? (
            <Button aria-haspopup="dialog" onClick={() => launch(primary)}>
              <PrimaryIcon aria-hidden="true" />
              {t(m("hosting.action"), { action: primary })}
            </Button>
          ) : null}
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button variant="outline">
                {t(m("hosting.customer.more"))}
                <ChevronDown aria-hidden="true" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              {st?.throttled
                ? may("unthrottle") && (
                    <DropdownMenuItem onSelect={() => launch("unthrottle")}>
                      {t(m("hosting.action"), { action: "unthrottle" })}
                    </DropdownMenuItem>
                  )
                : may("throttle") && (
                    <DropdownMenuItem onSelect={() => launch("throttle")}>
                      {t(m("hosting.action"), { action: "throttle" })}
                    </DropdownMenuItem>
                  )}
              {may("notify") ? (
                <DropdownMenuItem onSelect={() => launch("notify")}>
                  {t(m("hosting.action"), { action: "notify" })}
                </DropdownMenuItem>
              ) : null}
              {can("hosting.customer.update") ? (
                <DropdownMenuItem asChild>
                  <Link to={`/hosting/customers/${c.id}/edit`}>
                    {t(m("hosting.customer.change"))}
                  </Link>
                </DropdownMenuItem>
              ) : null}
              {state !== "terminated" && may("terminate") ? (
                <>
                  <DropdownMenuSeparator />
                  <DropdownMenuItem destructive onSelect={() => launch("terminate")}>
                    {t(m("hosting.action"), { action: "terminate" })}
                  </DropdownMenuItem>
                </>
              ) : null}
            </DropdownMenuContent>
          </DropdownMenu>
        </div>
      </header>

      {state === "suspended" && c.spec.suspension ? (
        <Alert tone="warning" title={t(m("hosting.customer.suspendedTitle"))}>
          {t(m("hosting.customer.suspendedBody"), {
            reason: c.spec.suspension.reason,
            automatic: c.spec.suspension.automatic ? "yes" : "no",
          })}
          {c.spec.suspension.message ? (
            <span className="block">{c.spec.suspension.message}</span>
          ) : null}
          {st?.suspendedAt ? (
            <span className="block text-muted-foreground">
              <When time={st.suspendedAt} />
            </span>
          ) : null}
        </Alert>
      ) : null}
      {state === "terminated" && st?.removeAt ? (
        <Alert tone="danger" title={t(m("hosting.customer.terminatedTitle"))}>
          {t(m("hosting.customer.terminatedBody"), { when: f.dateTime(new Date(st.removeAt)) })}
        </Alert>
      ) : null}
      {st?.throttled ? (
        <Alert tone="warning" title={t(m("hosting.customer.throttledTitle"))}>
          {c.spec.throttle?.automatic
            ? t(m("hosting.customer.throttledAutomatic"), {
                what: meterWords.title(
                  c.spec.throttle.meter ?? "",
                  st.usage?.find((l) => l.meter === c.spec.throttle?.meter)?.title,
                ),
              })
            : (c.spec.throttle?.reason ?? t(m("hosting.customer.throttledManual")))}
        </Alert>
      ) : null}

      <div className="grid gap-6 lg:grid-cols-3">
        <div className="flex flex-col gap-6 lg:col-span-2">
          <Section
            title={t(m("hosting.customer.usage"))}
            {...(st?.usageAt
              ? {
                  description: t(m("hosting.customer.measured"), {
                    when: f.relative(new Date(st.usageAt)),
                  }),
                }
              : {})}
          >
            <UsageList
              lines={st?.usage ?? []}
              days={trendDays}
              {...(usage.data?.history ? { history: usage.data.history } : {})}
            />
          </Section>
          {c.scope.id ? (
            <Section
              title={t(m("hosting.customer.resources"))}
              description={t(m("hosting.customer.resourcesHelp"))}
            >
              <ResourcesNow account={c.scope.id} />
            </Section>
          ) : null}
        </div>
        <div className="flex flex-col gap-6">
          <Section title={t(m("hosting.customer.plan"))}>
            <dl className="flex flex-col gap-3">
              <Fact label={t(m("hosting.customer.planName"))}>
                {can("hosting.plan.read") ? (
                  <Link
                    className="underline-offset-4 hover:underline"
                    to={`/hosting/plans/${c.spec.plan}`}
                  >
                    {st?.plan?.name ?? c.spec.plan}
                  </Link>
                ) : (
                  (st?.plan?.name ?? c.spec.plan)
                )}
              </Fact>
              {st?.resources?.memory ? (
                <Fact label={t(m("hosting.plan.memory"))}>
                  {f.bytes(st.resources.memory, { binary: true })}
                </Fact>
              ) : null}
              {st?.resources?.cpu ? (
                <Fact label={t(m("hosting.plan.cpu"))}>
                  {t(m("hosting.plan.cpuValue"), { percent: st.resources.cpu })}
                </Fact>
              ) : null}
              {st?.quota?.limitBytes ? (
                <Fact label={t(m("hosting.customer.quota"))}>
                  {formatAmount(f, st.quota.limitBytes, "bytes")}
                  <span className="block text-muted-foreground text-xs">
                    {st.quota.enforced
                      ? t(m("hosting.customer.quotaEnforced"))
                      : st.quota.reason
                        ? t(m("hosting.customer.quotaReason"), { reason: st.quota.reason })
                        : (st.quota.note ?? "")}
                  </span>
                </Fact>
              ) : null}
              {Object.keys(c.spec.overrides ?? {}).length > 0 ? (
                <Fact label={t(m("hosting.customer.overrides"))}>
                  {intl.formatList(
                    Object.entries(c.spec.overrides ?? {}).map(([meter, v]) => {
                      const line = st?.usage?.find((l) => l.meter === meter);
                      const amount = line
                        ? formatAmount(f, limits[meter] ?? v, line.unit)
                        : f.number(limits[meter] ?? v);
                      return t(m("hosting.customer.override"), {
                        meter: meterWords.title(meter, line?.title),
                        amount,
                      });
                    }),
                    { type: "unit" },
                  )}
                </Fact>
              ) : null}
              {st?.addresses?.length ? (
                <Fact label={t(m("hosting.customer.addresses"))}>{st.addresses.join(", ")}</Fact>
              ) : null}
            </dl>
          </Section>
          <Section title={t(m("hosting.customer.customer"))}>
            <dl className="flex flex-col gap-3">
              <Fact label={t(m("hosting.customer.contact"))}>
                {c.spec.contact?.email
                  ? c.spec.contact.name
                    ? t(m("hosting.customer.contactName"), {
                        name: c.spec.contact.name,
                        email: c.spec.contact.email,
                      })
                    : c.spec.contact.email
                  : t(m("hosting.customer.noContact"))}
              </Fact>
              {c.spec.billing?.system ? (
                <Fact label={t(m("hosting.customer.billing"))}>
                  {t(m("hosting.customer.billingValue"), {
                    system: c.spec.billing.system,
                    service: c.spec.billing.service ?? "",
                    hasService: c.spec.billing.service ? "yes" : "no",
                  })}
                </Fact>
              ) : null}
              {account ? (
                <Fact label={t(m("hosting.customer.account"))}>
                  <Link
                    className="underline-offset-4 hover:underline"
                    to={`/core/accounts/${account.id}`}
                  >
                    {account.spec.slug}
                  </Link>
                </Fact>
              ) : null}
              {suspendedAt.length > 0 ? (
                <Fact label={t(m("hosting.customer.hosts"))}>
                  <span translate="no">{suspendedAt.join(", ")}</span>
                </Fact>
              ) : null}
            </dl>
          </Section>
        </div>
      </div>
      {changes.dialog}
      <SuspendDialog customer={c} open={suspending} onOpenChange={setSuspending} />
    </div>
  );
}
