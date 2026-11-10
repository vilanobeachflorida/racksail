import type { ResourceContext } from "@/modules/types";
import { FilesMessages } from "../i18n";
import { SessionLog } from "../screens/sessions";

/** Who opened terminals with an account's shell, on its own screen. */
export default function AccountTerminalsTab({ resource }: ResourceContext) {
  return (
    <FilesMessages>
      <SessionLog account={resource.id} />
    </FilesMessages>
  );
}
