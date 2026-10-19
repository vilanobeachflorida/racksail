import { FolderOpen } from "lucide-react";
import { useIntl } from "react-intl";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState } from "@/design/components/ui/states";
import type { ResourceContext } from "@/modules/types";
import { ownerLabel, useVolumes } from "./data";
import { m } from "./ids";
import { VolumeTable } from "./volumes";

/** The storage tab of a share, an app or a VM: the volumes made for it. */
export default function OwnerVolumesTab({ resource }: ResourceContext) {
  const intl = useIntl();
  const volumes = useVolumes();
  if (volumes.pending) {
    return <Skeleton className="h-24 w-full" />;
  }
  const own = volumes.items.filter((v) => v.resource.labels?.[ownerLabel] === resource.id);
  if (own.length === 0) {
    return <EmptyState icon={FolderOpen} title={intl.formatMessage(m("storage.tab.empty"))} />;
  }
  return <VolumeTable volumes={own} label={intl.formatMessage(m("storage.tab.title"))} />;
}
