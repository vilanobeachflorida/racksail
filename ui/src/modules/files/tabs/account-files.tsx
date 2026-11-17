import type { ResourceContext } from "@/modules/types";
import { FilesMessages } from "../i18n";
import { FileBrowser } from "../screens/browser";

/** An account's files, on its own screen. */
export default function AccountFilesTab({ resource }: ResourceContext) {
  const slug = (resource.spec as { slug?: string } | undefined)?.slug ?? "";
  return (
    <FilesMessages>
      <FileBrowser account={{ id: resource.id, slug }} embedded />
    </FilesMessages>
  );
}
