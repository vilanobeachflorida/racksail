import { useMemo } from "react";
import { useIntl } from "react-intl";
import { useSession } from "@/app/identity/session";
import { resourceTitle, useKinds } from "@/app/screens/resources/kinds";
import { isForbidden, useResourceList } from "@/app/screens/resources/queries";
import { Field } from "@/design/components/ui/field";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { ownerOf, ownerValue } from "./components";
import { messages as m } from "./messages";
import type { Owner } from "./model";

// The fields that choose from a list bring the select's code, which the
// forms and tabs that show none, such as a stack's compose file, leave out.

/** A choice among values, each named by a message. */
export function ChoiceField<T extends string>({
  label,
  description,
  value,
  values,
  onChange,
  name,
  disabled,
}: {
  label: string;
  description?: string;
  value: T;
  values: readonly T[];
  onChange: (value: T) => void;
  /** What a value is called. */
  name: (value: T) => string;
  disabled?: boolean;
}) {
  return (
    <Field label={label} {...(description ? { description } : {})}>
      {(control) => (
        <Select value={value} onValueChange={(v) => onChange(v as T)} disabled={disabled ?? false}>
          <SelectTrigger {...control} className="max-w-md">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {values.map((v) => (
              <SelectItem key={v} value={v}>
                {name(v)}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      )}
    </Field>
  );
}

/** Who a new app or stack belongs to. */
export function OwnerField({
  owner,
  onChange,
  choices,
}: {
  owner: Owner;
  onChange: (owner: Owner) => void;
  choices: { value: string; label: string }[];
}) {
  const intl = useIntl();
  return (
    <Field label={intl.formatMessage(m.owner)} description={intl.formatMessage(m.ownerHelp)}>
      {(control) => (
        <Select value={ownerValue(owner)} onValueChange={(v) => onChange(ownerOf(v))}>
          <SelectTrigger {...control} className="max-w-md">
            <SelectValue placeholder={intl.formatMessage(m.choose)} />
          </SelectTrigger>
          <SelectContent>
            {choices.map((c) => (
              <SelectItem key={c.value} value={c.value}>
                {c.label}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      )}
    </Field>
  );
}

/**
 * Who a new app or stack can belong to: the server, and the accounts the
 * person can see, with why the accounts didn't load when they didn't.
 */
export function useOwners(): {
  choices: { value: string; label: string }[];
  error: unknown;
  retry: () => void;
} {
  const intl = useIntl();
  const { session } = useSession();
  const kinds = useKinds();
  const accountKind = kinds.data?.find((k) => k.name === "core.account");
  const listed = useResourceList(accountKind);
  const choices = useMemo(() => {
    const out = [{ value: "server", label: intl.formatMessage(m.ownerServer) }];
    const seen = new Set<string>();
    for (const a of listed.data?.items ?? []) {
      seen.add(a.id);
      out.push({ value: a.id, label: resourceTitle(accountKind, a) });
    }
    for (const a of session?.accounts ?? []) {
      if (!seen.has(a.id)) {
        seen.add(a.id);
        out.push({ value: a.id, label: a.name });
      }
    }
    return out;
  }, [intl, listed.data, session?.accounts, accountKind]);
  return {
    choices,
    // Someone who may not list the accounts is offered their own instead.
    error: listed.isError && !isForbidden(listed.error) ? listed.error : null,
    retry: () => void listed.refetch(),
  };
}
