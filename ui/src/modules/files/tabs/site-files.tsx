import type { ResourceContext } from "@/modules/types";
import { useAccounts } from "../api";
import { FilesMessages } from "../i18n";
import { ListSkeleton } from "../parts";
import { FileBrowser } from "../screens/browser";

/** A site's folder, in its account's files. */
function SiteFiles({ account, name }: { account: string; name: string }) {
  const accounts = useAccounts();
  if (accounts.isPending) {
    return <ListSkeleton />;
  }
  const slug = accounts.data?.find((a) => a.id === account)?.spec.slug ?? "";
  return <FileBrowser account={{ id: account, slug }} embedded start={`sites/${name}`} />;
}

/** The files of the site on screen, where its account keeps them. */
export default function SiteFilesTab({ resource }: ResourceContext) {
  const name = (resource.spec as { name?: string } | undefined)?.name ?? "";
  return (
    <FilesMessages>
      <SiteFiles account={resource.scope?.id ?? ""} name={name} />
    </FilesMessages>
  );
}
