import { Link } from "@tanstack/react-router";
import { FolderOpen, Share2 } from "lucide-react";
import type { ReactNode } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { kindPath, resourcePath } from "@/app/screens/resources/kinds";
import { Button } from "@/design/components/ui/button";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import {
  ownerLabel,
  type Pool,
  type PoolFolder,
  useKind,
  usePoolFolders,
  type Volume,
} from "./data";
import { m } from "./ids";
import { base, Section } from "./parts";

/** The kind of what a folder is shared as. */
const shareKind = "shares.share";

/**
 * A share's name made of a folder's, as a migration names the shares it
 * takes in: letters, without their accents, digits, dots, dashes and
 * underscores, with spaces made dashes, up to 64 characters.
 */
export function shareNameFor(folder: string): string {
  let name = "";
  for (const c of folder.normalize("NFD").replace(/[\u0300-\u036f]/g, "")) {
    if (/^[A-Za-z0-9._-]$/.test(c)) {
      name += c;
    } else if (c === " " || c === "+") {
      name += "-";
    }
  }
  return name.replace(/^[._-]+/, "").slice(0, 64);
}

/**
 * The folders at the top of a pool, such as those disks taken in from an
 * old server brought along, with what each is shared as, or a way to share
 * it where it is. A share made of a folder keeps its files as they are, so
 * this is how a pool taken in read-only shows that its files are all there
 * and makes them reachable before anything on its disks changes.
 */
export function PoolFolders({ pool, volumes }: { pool: Pool; volumes: Volume[] }) {
  const intl = useIntl();
  const allowed = usePermission();
  const folders = usePoolFolders(pool.id, Boolean(pool.status?.mounted));
  const shares = useKind(shareKind).kind;
  // Disks mounted for a migration to copy from aren't the server's to share.
  const canShare =
    shares !== undefined && !pool.resource.labels?.[ownerLabel] && allowed("shares.share.create");
  const title = intl.formatMessage(m("storage.pool.folders"));
  const description = intl.formatMessage(m("storage.pool.foldersHelp"));
  if (folders.isPending) {
    return (
      <Section title={title} description={description}>
        <Skeleton className="h-16 w-full" />
      </Section>
    );
  }
  if (folders.isError) {
    return (
      <Section title={title} description={description}>
        <ErrorState
          title={intl.formatMessage(m("storage.pool.foldersFailed"))}
          error={folders.error}
          headingLevel={3}
          onRetry={() => void folders.refetch()}
        />
      </Section>
    );
  }
  const list = folders.data.folders ?? [];
  // What keeps its data in a folder: the share it is, or else its volume,
  // which says what it is for when that can be seen.
  const use = (f: PoolFolder): ReactNode => {
    const volume = volumes.find((v) => v.id === f.volume);
    const link = (to: string) => (chunks: ReactNode[]) => (
      <Link to={to} className="font-medium hover:underline focus-visible:focus-ring" translate="no">
        {chunks}
      </Link>
    );
    if (f.owner && f.ownerKind === shareKind && shares) {
      return intl.formatMessage(
        m(f.inside ? "storage.pool.folderSharedInside" : "storage.pool.folderShared"),
        {
          name: f.ownerName ?? f.owner,
          link: link(resourcePath(shares, f.owner)),
        },
      );
    }
    if (f.owner) {
      return intl.formatMessage(
        m(f.inside ? "storage.pool.folderUsedInside" : "storage.pool.folderUsed"),
        {
          name: f.ownerName ?? f.owner,
          link: link(`${base}/volumes/${f.volume}`),
        },
      );
    }
    return intl.formatMessage(
      m(f.inside ? "storage.pool.folderVolumeInside" : "storage.pool.folderVolume"),
      {
        name: volume?.spec.name ?? f.volume ?? "",
        link: link(`${base}/volumes/${f.volume}`),
      },
    );
  };
  return (
    <Section title={title} description={description}>
      {!folders.data.mounted ? (
        <EmptyState
          icon={FolderOpen}
          title={intl.formatMessage(m("storage.pool.foldersUnmounted"))}
        />
      ) : list.length === 0 ? (
        <EmptyState icon={FolderOpen} title={intl.formatMessage(m("storage.pool.noFolders"))} />
      ) : (
        <ul className="flex flex-col gap-2">
          {list.map((f) => (
            <li
              key={f.path}
              className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-border p-3"
            >
              <span className="flex min-w-0 flex-col">
                <span className="font-medium" translate="no">
                  {f.name}
                </span>
                <span className="break-all font-mono text-muted-foreground text-xs" translate="no">
                  {f.path}
                </span>
              </span>
              {f.volume ? (
                <span className="text-muted-foreground text-sm">{use(f)}</span>
              ) : canShare && shares ? (
                <Button asChild variant="outline" size="sm">
                  <Link
                    to={`${kindPath(shares)}/new`}
                    search={{ pool: pool.id, existing: f.path, name: shareNameFor(f.name) }}
                    aria-label={intl.formatMessage(m("storage.pool.folderShareLabel"), {
                      name: f.name,
                    })}
                  >
                    <Share2 aria-hidden="true" />
                    {intl.formatMessage(m("storage.pool.folderShare"))}
                  </Link>
                </Button>
              ) : null}
            </li>
          ))}
        </ul>
      )}
    </Section>
  );
}
