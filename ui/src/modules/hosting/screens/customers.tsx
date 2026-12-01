import { Link, useNavigate } from "@tanstack/react-router";
import { BriefcaseBusiness, CirclePause, Gauge, Plus } from "lucide-react";
import { useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { Input } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState, StatTile } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/design/components/ui/tabs";
import { useFormat } from "@/lib/format";
import {
  type Customer,
  customerState,
  type UsageLine,
  useAccounts,
  useCustomers,
  useOverview,
  usePlans,
} from "../api";
import { CustomerLink, CustomerStateBadges, useMeterWords } from "../components";
import { m } from "../ids";
import { OpenAccount } from "../open-account";

type Filter = "all" | "active" | "suspended" | "terminated" | "limits";

/** The line of an account's usage closest to its limit, when it uses any of one. */
export function worstLine(lines: readonly UsageLine[] | null | undefined): UsageLine | undefined {
  let worst: UsageLine | undefined;
  for (const l of lines ?? []) {
    if (l.limit === undefined || ((l.percent ?? 0) === 0 && l.level === "ok")) {
      continue;
    }
    if (!worst || (l.percent ?? 0) > (worst.percent ?? 0)) {
      worst = l;
    }
  }
  return worst;
}

function matches(c: Customer, filter: Filter): boolean {
  const state = customerState(c);
  switch (filter) {
    case "all":
      return true;
    case "limits":
      return (c.status?.usage ?? []).some((l) => l.level !== "ok");
    default:
      return state === filter;
  }
}

/**
 * The hosting business at a glance: how many accounts are active,
 * suspended, terminated or over a limit, and every customer with their
 * plan, state and the limit they are closest to.
 */
export function CustomersScreen({ opening: openAtStart = false }: { opening?: boolean }) {
  const intl = useIntl();
  const f = useFormat();
  const navigate = useNavigate();
  const t = intl.formatMessage;
  const meterWords = useMeterWords();
  const can = usePermission();
  const customers = useCustomers();
  const accounts = useAccounts();
  const plans = usePlans();
  const overview = useOverview();
  const [filter, setFilter] = useState<Filter>("all");
  const [search, setSearch] = useState("");
  const [opening, setOpening] = useState(openAtStart);
  // Reached to open an account, the screen goes back to the list when none is opened.
  const back = openAtStart ? () => void navigate({ to: "/hosting", replace: true }) : undefined;

  const planNames = useMemo(
    () => new Map((plans.data ?? []).map((p) => [p.id, p.spec.name])),
    [plans.data],
  );
  const rows = useMemo(() => {
    const q = search.trim().toLowerCase();
    return (customers.data ?? []).filter((c) => {
      if (!matches(c, filter)) {
        return false;
      }
      if (!q) {
        return true;
      }
      const a = accounts.data?.get(c.scope.id ?? "");
      return [a?.spec.name, a?.spec.slug, c.status?.plan?.name, c.spec.billing?.service]
        .filter(Boolean)
        .some((v) => String(v).toLowerCase().includes(q));
    });
  }, [customers.data, accounts.data, filter, search]);

  const o = overview.data;
  const list = customers.isPending ? (
    <Skeleton className="h-48" />
  ) : customers.isError ? (
    <ErrorState
      title={t(m("hosting.customers.failed"))}
      error={customers.error}
      onRetry={() => void customers.refetch()}
    />
  ) : (customers.data ?? []).length === 0 ? (
    <EmptyState
      icon={BriefcaseBusiness}
      title={t(m("hosting.customers.empty"))}
      description={t(m("hosting.customers.emptyHelp"))}
      action={
        <Button asChild variant="outline">
          <Link to="/hosting/plans">{t(m("hosting.nav.plans"))}</Link>
        </Button>
      }
    />
  ) : (
    <Table aria-label={t(m("hosting.nav.customers"))}>
      <TableHeader>
        <TableRow>
          <TableHead>{t(m("hosting.customers.account"))}</TableHead>
          <TableHead>{t(m("hosting.customers.plan"))}</TableHead>
          <TableHead>{t(m("hosting.customers.state"))}</TableHead>
          <TableHead>{t(m("hosting.customers.closest"))}</TableHead>
          <TableHead>{t(m("hosting.customers.billing"))}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {rows.map((c) => {
          const a = accounts.data?.get(c.scope.id ?? "");
          const worst = worstLine(c.status?.usage);
          return (
            <TableRow key={c.id}>
              <TableCell>
                <CustomerLink id={c.id}>{a?.spec.name ?? c.scope.id}</CustomerLink>
                {a ? (
                  <span className="block text-muted-foreground text-xs">{a.spec.slug}</span>
                ) : null}
              </TableCell>
              <TableCell>
                {c.status?.plan?.name ?? planNames.get(c.spec.plan) ?? c.spec.plan}
              </TableCell>
              <TableCell>
                <CustomerStateBadges customer={c} />
              </TableCell>
              <TableCell>
                {worst
                  ? t(m("hosting.customers.closestValue"), {
                      what: meterWords.title(worst.meter, worst.title),
                      percent: worst.percent ?? 0,
                    })
                  : f.none}
              </TableCell>
              <TableCell className="font-mono text-xs">{c.spec.billing?.service ?? ""}</TableCell>
            </TableRow>
          );
        })}
      </TableBody>
    </Table>
  );
  return (
    <div className="flex flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex flex-col gap-1">
          <h1 className="font-semibold text-2xl">{t(m("hosting.nav.customers"))}</h1>
          <p className="text-muted-foreground text-sm">{t(m("hosting.customers.description"))}</p>
        </div>
        <div className="flex flex-wrap gap-2">
          <Button asChild variant="outline">
            <Link to="/hosting/usage">
              <Gauge aria-hidden="true" />
              {t(m("hosting.usage.title"))}
            </Link>
          </Button>
          <Button asChild variant="outline">
            <Link to="/hosting/suspensions">
              <CirclePause aria-hidden="true" />
              {t(m("hosting.suspensions.title"))}
            </Link>
          </Button>
          {can("core.account.create") ? (
            <Button aria-haspopup="dialog" onClick={() => setOpening(true)}>
              <Plus aria-hidden="true" />
              {t(m("hosting.open.title"))}
            </Button>
          ) : null}
        </div>
      </header>

      <div className="grid grid-cols-2 gap-3 md:grid-cols-4">
        {overview.isPending ? (
          [0, 1, 2, 3].map((i) => <Skeleton key={i} className="h-20" />)
        ) : (
          <>
            <StatTile label={t(m("hosting.overview.active"))} value={o?.active ?? 0} />
            <StatTile label={t(m("hosting.overview.suspended"))} value={o?.suspended ?? 0} />
            <StatTile label={t(m("hosting.overview.terminated"))} value={o?.terminated ?? 0} />
            <StatTile label={t(m("hosting.overview.overLimit"))} value={o?.overLimit ?? 0} />
          </>
        )}
      </div>

      {/* The tabs filter the list below, which is their panel. */}
      <Tabs
        value={filter}
        onValueChange={(v) => setFilter(v as Filter)}
        className="flex flex-col gap-6"
      >
        <div className="flex flex-wrap items-center justify-between gap-3">
          <TabsList aria-label={t(m("hosting.customers.filter"))}>
            {(["all", "active", "suspended", "terminated", "limits"] as const).map((f) => (
              <TabsTrigger key={f} value={f}>
                {t(m("hosting.customers.show"), { filter: f })}
              </TabsTrigger>
            ))}
          </TabsList>
          <Input
            type="search"
            className="w-full max-w-xs"
            value={search}
            placeholder={t(m("hosting.customers.search"))}
            aria-label={t(m("hosting.customers.search"))}
            onChange={(e) => setSearch(e.target.value)}
          />
        </div>
        <TabsContent value={filter} className="pt-0">
          {list}
        </TabsContent>
      </Tabs>
      <OpenAccount open={opening} onOpenChange={setOpening} {...(back ? { onCancel: back } : {})} />
    </div>
  );
}

export default function Customers() {
  return <CustomersScreen />;
}
