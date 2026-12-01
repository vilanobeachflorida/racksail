import { Link } from "@tanstack/react-router";
import { Database, Download, Plus } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { EmptyState } from "@/design/components/ui/states";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/design/components/ui/tabs";
import { type PoolType, usePools } from "./data";
import { m } from "./ids";
import { base, Gate, ScreenHeader, StorageScreen } from "./parts";
import { PoolCard } from "./pool-card";

type Filter = "all" | PoolType;

const filters: { value: Filter; label: ReturnType<typeof m> }[] = [
  { value: "all", label: m("storage.pools.filter.all") },
  { value: "btrfs", label: m("storage.pools.filter.btrfs") },
  { value: "mdadm", label: m("storage.pools.filter.mdadm") },
  { value: "zfs", label: m("storage.pools.filter.zfs") },
  { value: "parity", label: m("storage.pools.filter.parity") },
];

function Pools() {
  const intl = useIntl();
  const allowed = usePermission();
  const pools = usePools();
  const [filter, setFilter] = useState<Filter>("all");
  const shown = pools.items.filter((p) => filter === "all" || p.spec.type === filter);
  const canCreate = allowed("storage.pool.create");
  return (
    <Gate
      pending={pools.pending}
      error={pools.error}
      failed={intl.formatMessage(m("storage.pools.failed"))}
      onRetry={() => void pools.refetch()}
    >
      <div className="mx-auto flex max-w-6xl flex-col gap-6">
        <ScreenHeader
          title={intl.formatMessage(m("storage.pools.title"))}
          description={intl.formatMessage(m("storage.pools.description"))}
          actions={
            canCreate ? (
              <>
                <Button asChild variant="outline">
                  <Link to={`${base}/import`}>
                    <Download aria-hidden="true" />
                    {intl.formatMessage(m("storage.import.open"))}
                  </Link>
                </Button>
                {/* With no pools, making one is the empty list's one step. */}
                {pools.items.length > 0 ? (
                  <Button asChild>
                    <Link to={`${base}/pools/new`}>
                      <Plus aria-hidden="true" />
                      {intl.formatMessage(m("storage.pools.new"))}
                    </Link>
                  </Button>
                ) : null}
              </>
            ) : null
          }
        />
        {pools.items.length === 0 ? (
          <EmptyState
            icon={Database}
            title={intl.formatMessage(m("storage.pools.empty"))}
            description={intl.formatMessage(m("storage.pools.emptyHelp"))}
            action={
              canCreate ? (
                <Button asChild>
                  <Link to={`${base}/pools/new`}>{intl.formatMessage(m("storage.pools.new"))}</Link>
                </Button>
              ) : null
            }
          />
        ) : (
          // The tabs filter the pools below, which are their panel.
          <Tabs
            value={filter}
            onValueChange={(v) => setFilter(v as Filter)}
            className="flex flex-col gap-6"
          >
            <TabsList aria-label={intl.formatMessage(m("storage.pools.filter"))}>
              {filters.map((f) => (
                <TabsTrigger key={f.value} value={f.value}>
                  {intl.formatMessage(f.label, {
                    count: pools.items.filter((p) => f.value === "all" || p.spec.type === f.value)
                      .length,
                  })}
                </TabsTrigger>
              ))}
            </TabsList>
            <TabsContent value={filter} className="pt-0">
              {shown.length === 0 ? (
                <EmptyState
                  icon={Database}
                  title={intl.formatMessage(m("storage.pools.emptyFilter"))}
                  description={intl.formatMessage(m("storage.pools.emptyHelp"))}
                />
              ) : (
                <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
                  {shown.map((p) => (
                    <PoolCard key={p.id} pool={p} />
                  ))}
                </div>
              )}
            </TabsContent>
          </Tabs>
        )}
      </div>
    </Gate>
  );
}

export default function PoolsScreen() {
  return (
    <StorageScreen>
      <Pools />
    </StorageScreen>
  );
}
