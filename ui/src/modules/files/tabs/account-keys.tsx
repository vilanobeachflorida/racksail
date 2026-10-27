import type { ResourceContext } from "@/modules/types";
import { FilesMessages } from "../i18n";
import { KeysList } from "../screens/ssh-keys";

/** Every SSH key that signs in to an account, on its own screen. */
export default function AccountKeysTab({ resource }: ResourceContext) {
  return (
    <FilesMessages>
      <KeysList account={resource.id} />
    </FilesMessages>
  );
}
