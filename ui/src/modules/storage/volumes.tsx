import { Link } from "@tanstack/react-router";
import { FolderOpen, Plus } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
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
import { useFormat } from "@/lib/format";
import { usePools, useVolumes, type Volume } from "./data";
import { m } from "./ids";
import { base, Gate, ScreenHeader, StorageScreen } from "./parts";

export const purposeMessages = {
  share: m("storage.purpose.share"),
  app: m("storage.purpose.app"),
  vm: m("storage.purpose.vm"),
  backup: m("storage.purpose.backup"),
} as const;

/**
 * A volume's space: what it uses, of its quota when it has one. Only Btrfs
 * and ZFS count what each volume holds, where even an empty one takes some.
 */
export function VolumeSpace({ volume }: { volume: Volume }) {
  const intl = useIntl();
  const f = useFormat();
  const used = volume.status?.usedBytes ?? 0;
  const quota = volume.spec.quotaBytes;
  return (
    <span className="tabular-nums">
      {quota
        ? intl.formatMessage(m("storage.volume.usedOfQuota"), {
            used: f.bytes(used),
            quota: f.bytes(quota),
          })
        : used > 0
          ? f.bytes(used)
          : intl.formatMessage(m("storage.volume.unmeasured"))}
    </span>
  );
}

/** A table of volumes, with their pools and what they are for. */
export function VolumeTable({ volumes, label }: { volumes: Volume[]; label: string }) {
  const intl = useIntl();
  const pools = usePools();
  const names = new Map(pools.items.map((p) => [p.id, p.spec.name]));
  return (
    <Table aria-label={label}>
      <TableHeader>
        <TableRow>
          <TableHead>{intl.formatMessage(m("storage.volumes.col.name"))}</TableHead>
          <TableHead>{intl.formatMessage(m("storage.volumes.col.pool"))}</TableHead>
          <TableHead>{intl.formatMessage(m("storage.volumes.col.purpose"))}</TableHead>
          <TableHead>{intl.formatMessage(m("storage.volumes.col.space"))}</TableHead>
          <TableHead>{intl.formatMessage(m("storage.volumes.col.snapshots"))}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {volumes.map((v) => (
          <TableRow key={v.id}>
            <TableCell>
              <span className="flex flex-col">
                <Link
                  to={`${base}/volumes/${v.id}`}
                  className="font-medium hover:underline focus-visible:focus-ring"
                >
                  {v.spec.name}
                </Link>
                <span className="font-mono text-muted-foreground text-xs">
                  {v.status?.path ?? ""}
                </span>
              </span>
            </TableCell>
            <TableCell>
              <Link
                to={`${base}/pools/${v.spec.pool}`}
                className="hover:underline focus-visible:focus-ring"
              >
                {names.get(v.spec.pool) ?? v.spec.pool}
              </Link>
            </TableCell>
            <TableCell>
              <span className="flex flex-wrap gap-1">
                <Badge variant="outline">
                  {intl.formatMessage(purposeMessages[v.spec.purpose])}
                </Badge>
                {v.spec.kept ? (
                  <Badge variant="warning">{intl.formatMessage(m("storage.volume.kept"))}</Badge>
                ) : null}
              </span>
            </TableCell>
            <TableCell>
              <VolumeSpace volume={v} />
            </TableCell>
            <TableCell className="tabular-nums">{(v.status?.snapshots ?? []).length}</TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}

function Volumes() {
  const intl = useIntl();
  const allowed = usePermission();
  const volumes = useVolumes();
  const pools = usePools();
  const kept = volumes.items.filter((v) => v.spec.kept);
  const owned = volumes.items.filter((v) => !v.spec.kept);
  const canCreate = allowed("storage.volume.create") && pools.items.length > 0;
  return (
    <Gate
      pending={volumes.pending}
      error={volumes.error}
      failed={intl.formatMessage(m("storage.volumes.failed"))}
      onRetry={() => void volumes.refetch()}
    >
      <div className="mx-auto flex max-w-6xl flex-col gap-6">
        <ScreenHeader
          title={intl.formatMessage(m("storage.volumes.title"))}
          description={intl.formatMessage(m("storage.volumes.description"))}
          actions={
            canCreate ? (
              <Button asChild>
                <Link to={`${base}/volumes/new`}>
                  <Plus aria-hidden="true" />
                  {intl.formatMessage(m("storage.volumes.new"))}
                </Link>
              </Button>
            ) : null
          }
        />
        {volumes.items.length === 0 ? (
          <EmptyState
            icon={FolderOpen}
            title={intl.formatMessage(m("storage.volumes.empty"))}
            description={intl.formatMessage(m("storage.volumes.emptyHelp"))}
          />
        ) : (
          <VolumeTable volumes={owned} label={intl.formatMessage(m("storage.volumes.title"))} />
        )}
        {kept.length > 0 ? (
          <div className="flex flex-col gap-2">
            <h2 className="font-semibold text-lg">
              {intl.formatMessage(m("storage.volumes.keptTitle"))}
            </h2>
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("storage.volumes.keptHelp"))}
            </p>
            <VolumeTable
              volumes={kept}
              label={intl.formatMessage(m("storage.volumes.keptTitle"))}
            />
          </div>
        ) : null}
      </div>
    </Gate>
  );
}

export default function VolumesScreen() {
  return (
    <StorageScreen>
      <Volumes />
    </StorageScreen>
  );
}
