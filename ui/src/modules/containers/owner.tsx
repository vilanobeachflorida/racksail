import { useIntl } from "react-intl";
import { useAccountNames } from "@/app/identity/grants";
import { useSession } from "@/app/identity/session";
import type { Resource } from "@/app/screens/resources/kinds";
import { messages as m } from "./messages";

/**
 * Who a resource belongs to, in words: the server, or its account by name,
 * from the accounts the person can see or their own, and by its ID only
 * when neither names it. It's apart from the forms' parts, so the forms
 * don't load the account list it reads the names from.
 */
export function OwnerText({ resource }: { resource: Resource }) {
  const intl = useIntl();
  const names = useAccountNames();
  const { session } = useSession();
  const id = resource.scope.id ?? "";
  const own = session?.accounts?.find((a) => a.id === id);
  const name = names.get(id) ?? (own ? `${own.name} (${own.slug})` : id);
  return (
    <span className="text-muted-foreground text-sm">
      {resource.scope.level === "server"
        ? intl.formatMessage(m.ownerServer)
        : intl.formatMessage(m.ownerAccount, { name })}
    </span>
  );
}
