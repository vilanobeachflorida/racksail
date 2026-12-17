import { Link } from "@tanstack/react-router";
import { Database, Download, HardDrive, Plus, Server } from "lucide-react";
import type { ReactNode } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import { EmptyState, StatTile } from "@/design/components/ui/states";
import { codedText } from "@/lib/coded";
import { useFormat } from "@/lib/format";
import {
  type Disk,
  diskName,
  freeDisks,
  type Pool,
  useDisks,
  useInventory,
  usePools,
} from "./data";
import { m } from "./ids";
import { base, Gate, ProblemList, ScreenHeader, Section, StorageScreen } from "./parts";
import { PoolCard } from "./pool-card";

interface Attention {
  key: string;
  tone: "danger" | "warning" | "info";
  title: string;
  body?: ReactNode;
  to: string;
  open: string;
}

/** What needs someone's attention, the most urgent first. */
function useAttention(pools: readonly Pool[], disks: readonly Disk[], unwatched: number) {
  const intl = useIntl();
  const out: Attention[] = [];
  for (const d of disks) {
    const s = d.status;
    const name = diskName(d.spec);
    const to = `${base}/disks/${d.id}`;
    const open = intl.formatMessage(m("storage.overview.openDisk"));
    if (s && !s.present && (s.observedGeneration ?? 0) > 0) {
      out.push({
        key: `disk-missing-${d.id}`,
        tone: "danger",
        title: intl.formatMessage(m("storage.overview.diskMissing"), { disk: name }),
        to,
        open,
      });
    } else if (s?.health === "failing") {
      out.push({
        key: `disk-failing-${d.id}`,
        tone: "danger",
        title: intl.formatMessage(m("storage.overview.diskFailing"), { disk: name }),
        body: <ProblemList problems={s.problems} of="disk" />,
        to,
        open,
      });
    } else if (s?.health === "warning") {
      out.push({
        key: `disk-warning-${d.id}`,
        tone: "warning",
        title: intl.formatMessage(m("storage.overview.diskWarning"), { disk: name }),
        body: <ProblemList problems={s.problems} of="disk" />,
        to,
        open,
      });
    }
  }
  for (const p of pools) {
    const s = p.status;
    const to = `${base}/pools/${p.id}`;
    const open = intl.formatMessage(m("storage.overview.openPool"));
    if (s?.health === "failing" || s?.health === "degraded") {
      out.push({
        key: `pool-health-${p.id}`,
        tone: s.health === "failing" ? "danger" : "warning",
        title: intl.formatMessage(
          s.health === "failing"
            ? m("storage.overview.poolFailing")
            : m("storage.overview.poolDegraded"),
          { pool: p.spec.name },
        ),
        body: <ProblemList problems={s.problems} of="pool" />,
        to,
        open,
      });
    }
    if (s?.phase === "failed" && s.message) {
      out.push({
        key: `pool-change-${p.id}`,
        tone: "danger",
        title: intl.formatMessage(m("storage.overview.poolChangeFailed"), { pool: p.spec.name }),
        body: codedText(intl, s),
        to,
        open,
      });
    }
    const days = s?.forecast?.daysToFull;
    if (s?.problems?.includes("nearly_full")) {
      out.push({
        key: `pool-full-${p.id}`,
        tone: "warning",
        title: intl.formatMessage(m("storage.overview.poolFull"), { pool: p.spec.name }),
        to,
        open,
      });
    } else if (days !== undefined && days <= 30) {
      out.push({
        key: `pool-filling-${p.id}`,
        tone: "warning",
        title: intl.formatMessage(m("storage.overview.poolFilling"), { pool: p.spec.name, days }),
        to,
        open,
      });
    }
    if (s?.draining?.length) {
      out.push({
        key: `pool-draining-${p.id}`,
        tone: "info",
        title: intl.formatMessage(m("storage.overview.poolDraining"), { pool: p.spec.name }),
        to,
        open,
      });
    }
    if (p.spec.readOnly) {
      out.push({
        key: `pool-readonly-${p.id}`,
        tone: "info",
        title: intl.formatMessage(m("storage.overview.poolReadOnly"), { pool: p.spec.name }),
        to,
        open,
      });
    }
  }
  if (unwatched > 0) {
    out.push({
      key: "unwatched",
      tone: "info",
      title: intl.formatMessage(m("storage.overview.unwatched"), { count: unwatched }),
      to: `${base}/disks`,
      open: intl.formatMessage(m("storage.overview.openDisks")),
    });
  }
  const rank = { danger: 0, warning: 1, info: 2 };
  return out.sort((a, b) => rank[a.tone] - rank[b.tone]);
}

function Overview() {
  const intl = useIntl();
  const f = useFormat();
  const pools = usePools();
  const disks = useDisks();
  const inventory = useInventory();
  const serverDisks = (inventory.data?.disks ?? []).filter((d) => !d.removable);
  const watched = new Set(disks.items.map((d) => d.spec.serial));
  const unwatched = serverDisks.filter((d) => d.serial && !watched.has(d.serial));
  const attention = useAttention(pools.items, disks.items, unwatched.length);
  const size = pools.items.reduce((sum, p) => sum + (p.status?.sizeBytes ?? 0), 0);
  const used = pools.items.reduce((sum, p) => sum + (p.status?.usedBytes ?? 0), 0);
  const healthy = pools.items.filter((p) => p.status?.health === "healthy").length;
  const free = freeDisks(inventory.data);
  const candidates = inventory.data?.candidates ?? [];
  return (
    <Gate
      pending={pools.pending || disks.pending || inventory.isPending}
      error={inventory.error ?? pools.error ?? disks.error}
      failed={intl.formatMessage(m("storage.overview.failed"))}
      onRetry={() => void inventory.refetch()}
    >
      <div className="mx-auto flex max-w-6xl flex-col gap-6">
        <ScreenHeader
          title={intl.formatMessage(m("storage.overview.title"))}
          description={intl.formatMessage(m("storage.overview.description"))}
          actions={
            <>
              {candidates.length > 0 ? (
                <Button asChild variant="outline">
                  <Link to={`${base}/import`}>
                    <Download aria-hidden="true" />
                    {intl.formatMessage(m("storage.import.open"))}
                  </Link>
                </Button>
              ) : null}
              {/* Without pools, the empty list below offers the first one. */}
              {pools.items.length > 0 ? (
                <Button asChild>
                  <Link to={`${base}/pools/new`}>
                    <Plus aria-hidden="true" />
                    {intl.formatMessage(m("storage.pools.new"))}
                  </Link>
                </Button>
              ) : null}
            </>
          }
        />
        <div className="grid grid-cols-2 gap-4 lg:grid-cols-4">
          <StatTile
            icon={Database}
            label={intl.formatMessage(m("storage.overview.pools"))}
            value={f.number(pools.items.length)}
            delta={intl.formatMessage(m("storage.overview.poolsHealthy"), {
              healthy,
              count: pools.items.length,
            })}
          />
          <StatTile
            icon={Server}
            label={intl.formatMessage(m("storage.overview.capacity"))}
            value={f.bytes(size)}
            delta={intl.formatMessage(m("storage.overview.capacityUsed"), {
              used: f.bytes(used),
            })}
          />
          <StatTile
            icon={HardDrive}
            label={intl.formatMessage(m("storage.overview.disks"))}
            value={f.number(serverDisks.length)}
            delta={intl.formatMessage(m("storage.overview.disksWatched"), {
              count: disks.items.length,
            })}
          />
          <StatTile
            icon={HardDrive}
            label={intl.formatMessage(m("storage.overview.freeDisks"))}
            value={f.number(free.length)}
            delta={intl.formatMessage(m("storage.overview.freeDisksSize"), {
              size: f.bytes(free.reduce((sum, d) => sum + d.sizeBytes, 0)),
            })}
          />
        </div>
        <Section title={intl.formatMessage(m("storage.overview.attention"))}>
          {attention.length === 0 ? (
            <Alert tone="success" title={intl.formatMessage(m("storage.overview.allHealthy"))}>
              {intl.formatMessage(m("storage.overview.allHealthyHelp"))}
            </Alert>
          ) : (
            <ul className="flex flex-col gap-2">
              {attention.map((a) => (
                <li key={a.key}>
                  <Alert
                    tone={a.tone}
                    title={a.title}
                    actions={
                      <Button asChild size="sm" variant="outline">
                        <Link to={a.to}>{a.open}</Link>
                      </Button>
                    }
                  >
                    {a.body}
                  </Alert>
                </li>
              ))}
            </ul>
          )}
        </Section>
        <Section
          title={intl.formatMessage(m("storage.overview.poolsTitle"))}
          actions={
            pools.items.length > 0 ? (
              <Button asChild variant="link">
                <Link to={`${base}/pools`}>
                  {intl.formatMessage(m("storage.overview.allPools"))}
                </Link>
              </Button>
            ) : null
          }
        >
          {pools.items.length === 0 ? (
            <EmptyState
              icon={Database}
              title={intl.formatMessage(m("storage.pools.empty"))}
              description={intl.formatMessage(
                free.length > 0 ? m("storage.pools.emptyHelp") : m("storage.pools.emptyNoDisks"),
              )}
              action={
                <Button asChild>
                  <Link to={`${base}/pools/new`}>{intl.formatMessage(m("storage.pools.new"))}</Link>
                </Button>
              }
            />
          ) : (
            <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
              {pools.items.map((p) => (
                <PoolCard key={p.id} pool={p} />
              ))}
            </div>
          )}
        </Section>
      </div>
    </Gate>
  );
}

export default function OverviewScreen() {
  return (
    <StorageScreen>
      <Overview />
    </StorageScreen>
  );
}
