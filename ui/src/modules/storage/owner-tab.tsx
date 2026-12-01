import { FolderOpen } from "lucide-react";
import { useIntl } from "react-intl";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState } from "@/design/components/ui/states";
import type { ResourceContext } from "@/modules/types";
import { StorageMessages } from "./catalog";
import { ownerLabel, useVolumes } from "./data";
import { m } from "./ids";
import { VolumeTable } from "./volumes";

const loading = <Skeleton className="h-24 w-full" />;

/** The storage tab of a share, an app or a VM: the volumes made for it. */
export default function OwnerVolumesTab(props: ResourceContext) {
  return (
    <StorageMessages optional fallback={loading}>
      <OwnerVolumes {...props} />
    </StorageMessages>
  );
}

function OwnerVolumes({ resource }: ResourceContext) {
  const intl = useIntl();
  const volumes = useVolumes();
  if (volumes.pending) {
    return loading;
  }
  const own = volumes.items.filter((v) => v.resource.labels?.[ownerLabel] === resource.id);
  if (own.length === 0) {
    return (
      <EmptyState
        icon={FolderOpen}
        title={intl.formatMessage(m("storage.tab.empty"))}
        description={intl.formatMessage(m("storage.tab.emptyHelp"))}
      />
    );
  }
  return <VolumeTable volumes={own} label={intl.formatMessage(m("storage.tab.title"))} />;
}
