import { Link } from "@tanstack/react-router";
import { Eye, HardDrive, Thermometer } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { submitChanges } from "@/app/screens/changes/api";
import { createResource } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import { Badge } from "@/design/components/ui/display";
import { EmptyState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import { useStorageChange } from "./change";
import { type Disk, diskName, type InventoryDisk, useDisks, useInventory } from "./data";
import { m } from "./ids";
import { base, Gate, HealthDot, ScreenHeader, Section, StorageScreen } from "./parts";

/** What kind of disk it is, in a word: HDD, SSD, NVMe or USB. */
export function DiskKind({ disk }: { disk: Pick<InventoryDisk, "rotational" | "transport"> }) {
  const intl = useIntl();
  const id =
    disk.transport === "nvme"
      ? m("storage.disk.kind.nvme")
      : disk.transport === "usb"
        ? m("storage.disk.kind.usb")
        : disk.rotational
          ? m("storage.disk.kind.hdd")
          : m("storage.disk.kind.ssd");
  return <Badge variant="outline">{intl.formatMessage(id)}</Badge>;
}

/** What uses a disk now: the system, a pool, data of its own, or nothing. */
function DiskUse({ disk }: { disk: InventoryDisk }) {
  const intl = useIntl();
  if (disk.system) {
    return <Badge variant="neutral">{intl.formatMessage(m("storage.disk.use.system"))}</Badge>;
  }
  if (disk.pool) {
    return (
      <Link to={`${base}/pools/${disk.pool}`} className="hover:underline focus-visible:focus-ring">
        {intl.formatMessage(m("storage.disk.use.pool"), { pool: disk.poolName ?? disk.pool })}
      </Link>
    );
  }
  if (disk.available && disk.blank) {
    return <Badge variant="success">{intl.formatMessage(m("storage.disk.use.blank"))}</Badge>;
  }
  if (disk.available) {
    return <Badge variant="warning">{intl.formatMessage(m("storage.disk.use.data"))}</Badge>;
  }
  return <Badge variant="neutral">{intl.formatMessage(m("storage.disk.use.busy"))}</Badge>;
}

function Disks() {
  const intl = useIntl();
  const f = useFormat();
  const api = useApi();
  const allowed = usePermission();
  const inventory = useInventory();
  const disks = useDisks();
  const change = useStorageChange();
  const bySerial = new Map(disks.items.map((d) => [d.spec.serial, d]));
  const list = inventory.data?.disks ?? [];
  const present = new Set(list.map((d) => d.serial));
  const gone = disks.items.filter((d) => !present.has(d.spec.serial));
  const watch = (disk: InventoryDisk) => {
    const kind = disks.kind;
    if (!kind || !disk.serial) {
      return;
    }
    const serial = disk.serial;
    change.launch({
      title: intl.formatMessage(m("storage.disks.watchTitle"), { serial }),
      description: intl.formatMessage(m("storage.disks.watchHelp")),
      send: (options) =>
        createResource(api, kind, { spec: { serial }, scope: { level: "server" } }, options),
      onApplied: () => void inventory.refetch(),
    });
  };
  const watchAll = (unwatched: InventoryDisk[]) => {
    const kind = disks.kind;
    if (!kind || unwatched.length === 0) {
      return;
    }
    change.launch({
      title: intl.formatMessage(m("storage.disks.watchAllTitle"), { count: unwatched.length }),
      description: intl.formatMessage(m("storage.disks.watchHelp")),
      send: (options) =>
        submitChanges(
          api,
          {
            title: intl.formatMessage(m("storage.disks.watchAllTitle"), {
              count: unwatched.length,
            }),
            changes: unwatched.map((d) => ({
              op: "create" as const,
              kind: kind.name,
              scope: { level: "server" as const },
              spec: { serial: d.serial },
            })),
          },
          options,
        ),
      onApplied: () => void inventory.refetch(),
    });
  };
  const unwatched = list.filter((d) => d.serial && !d.system && !d.removable && !d.disk);
  const canWatch = allowed("storage.disk.create");
  return (
    <Gate
      pending={inventory.isPending || disks.pending}
      error={inventory.error ?? disks.error}
      failed={intl.formatMessage(m("storage.disks.failed"))}
      onRetry={() => void inventory.refetch()}
    >
      <div className="mx-auto flex max-w-6xl flex-col gap-6">
        <ScreenHeader
          title={intl.formatMessage(m("storage.disks.title"))}
          description={intl.formatMessage(m("storage.disks.description"))}
          actions={
            canWatch && unwatched.length > 0 ? (
              <Button variant="outline" onClick={() => watchAll(unwatched)}>
                <Eye aria-hidden="true" />
                {intl.formatMessage(m("storage.disks.watchAll"), { count: unwatched.length })}
              </Button>
            ) : null
          }
        />
        {list.length === 0 ? (
          <EmptyState icon={HardDrive} title={intl.formatMessage(m("storage.disks.empty"))} />
        ) : (
          <Table aria-label={intl.formatMessage(m("storage.disks.title"))}>
            <TableHeader>
              <TableRow>
                <TableHead>{intl.formatMessage(m("storage.disks.col.disk"))}</TableHead>
                <TableHead>{intl.formatMessage(m("storage.disks.col.serial"))}</TableHead>
                <TableHead>{intl.formatMessage(m("storage.disks.col.size"))}</TableHead>
                <TableHead>{intl.formatMessage(m("storage.disks.col.health"))}</TableHead>
                <TableHead>{intl.formatMessage(m("storage.disks.col.temperature"))}</TableHead>
                <TableHead>{intl.formatMessage(m("storage.disks.col.use"))}</TableHead>
                <TableHead>
                  <span className="sr-only">
                    {intl.formatMessage(m("storage.disks.col.actions"))}
                  </span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {list.map((d) => {
                const watched: Disk | undefined = d.serial ? bySerial.get(d.serial) : undefined;
                return (
                  <TableRow key={d.path}>
                    <TableCell>
                      <span className="flex items-center gap-2">
                        <span className="flex flex-col">
                          <span className="font-medium">
                            {watched ? diskName(watched.spec) : (d.model ?? d.name)}
                          </span>
                          <span className="text-muted-foreground text-xs">
                            {intl.formatMessage(m("storage.disks.device"), {
                              name: d.name,
                              model: d.model ?? "",
                            })}
                          </span>
                        </span>
                        <DiskKind disk={d} />
                      </span>
                    </TableCell>
                    <TableCell className="font-mono text-xs">{d.serial ?? ""}</TableCell>
                    <TableCell className="tabular-nums">{f.bytes(d.sizeBytes)}</TableCell>
                    <TableCell>
                      {watched ? (
                        <HealthDot health={watched.status?.health} />
                      ) : (
                        <span className="text-muted-foreground text-sm">
                          {intl.formatMessage(m("storage.disks.notWatched"))}
                        </span>
                      )}
                    </TableCell>
                    <TableCell className="tabular-nums">
                      {watched?.status?.temperatureC ? (
                        <span className="inline-flex items-center gap-1">
                          <Thermometer
                            className="size-4 text-muted-foreground"
                            aria-hidden="true"
                          />
                          {intl.formatMessage(m("storage.disk.celsius"), {
                            value: watched.status.temperatureC,
                          })}
                        </span>
                      ) : null}
                    </TableCell>
                    <TableCell>
                      <DiskUse disk={d} />
                    </TableCell>
                    <TableCell className="text-end">
                      {watched ? (
                        <Button asChild size="sm" variant="outline">
                          <Link to={`${base}/disks/${watched.id}`}>
                            {intl.formatMessage(m("storage.disks.open"))}
                          </Link>
                        </Button>
                      ) : d.serial && !d.system && canWatch ? (
                        <Button size="sm" variant="outline" onClick={() => watch(d)}>
                          {intl.formatMessage(m("storage.disks.watch"))}
                        </Button>
                      ) : null}
                    </TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        )}
        {gone.length > 0 ? (
          <Section
            title={intl.formatMessage(m("storage.disks.goneTitle"))}
            description={intl.formatMessage(m("storage.disks.goneHelp"))}
          >
            <ul className="flex flex-col gap-2">
              {gone.map((d) => (
                <li key={d.id} className="flex flex-wrap items-center gap-3">
                  <Link
                    to={`${base}/disks/${d.id}`}
                    className="font-medium hover:underline focus-visible:focus-ring"
                  >
                    {diskName(d.spec)}
                  </Link>
                  <span className="font-mono text-muted-foreground text-xs">{d.spec.serial}</span>
                </li>
              ))}
            </ul>
          </Section>
        ) : null}
      </div>
      {change.dialog}
    </Gate>
  );
}

export default function DisksScreen() {
  return (
    <StorageScreen>
      <Disks />
    </StorageScreen>
  );
}
