import { useId } from "react";
import { useIntl } from "react-intl";
import { Label } from "@/design/components/ui/field";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import type { Account } from "./api";
import { m } from "./m";

// Only the screens that choose an account bring the select's code; the
// editor works on the account its address names.

/** Chooses the account a screen works on, when there is more than one. */
export function AccountSelect({
  accounts,
  value,
  onChange,
}: {
  accounts: readonly Account[];
  value: string;
  onChange: (id: string) => void;
}) {
  const intl = useIntl();
  const id = useId();
  if (accounts.length < 2) {
    return null;
  }
  return (
    <div className="flex items-center gap-2">
      <Label htmlFor={id}>{intl.formatMessage(m("files.account.label"))}</Label>
      <Select value={value} onValueChange={onChange}>
        <SelectTrigger id={id} className="w-64">
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {accounts.map((a) => (
            <SelectItem key={a.id} value={a.id}>
              {intl.formatMessage(m("files.account.option"), {
                name: a.spec.name,
                slug: a.spec.slug,
              })}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </div>
  );
}
