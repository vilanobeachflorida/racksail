import type { ResourceContext } from "@/modules/types";
import { useAccounts } from "../api";
import { FilesMessages } from "../i18n";
import { ListSkeleton } from "../parts";
import { AccountTerminal } from "../screens/terminal";

/** A shell of the account whose shell access is on screen. */
function ShellTerminal({ account }: { account: string }) {
  const accounts = useAccounts();
  if (accounts.isPending) {
    return <ListSkeleton rows={3} />;
  }
  const slug = accounts.data?.find((a) => a.id === account)?.spec.slug ?? "";
  return <AccountTerminal account={account} slug={slug} dir="" />;
}

/** A shell of the account whose shell access is shown, in the browser. */
export default function ShellTerminalTab({ resource }: ResourceContext) {
  return (
    <FilesMessages>
      <ShellTerminal account={resource.scope?.id ?? ""} />
    </FilesMessages>
  );
}
