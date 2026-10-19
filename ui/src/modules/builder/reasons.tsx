import { useIntl } from "react-intl";
import type { RuntimeOption } from "./editor";
import { m } from "./messages";

const reasons = {
  not_in_line: m("builder.reason.not_in_line"),
  needs_package: m("builder.reason.needs_package"),
  needs_library: m("builder.reason.needs_library"),
} as const;

/** Why an extension or option can't be built, in the person's language. */
export function OptionReason({ option }: { option: RuntimeOption }) {
  const intl = useIntl();
  const reason = reasons[option.reason as keyof typeof reasons];
  if (!reason) {
    return <>{option.message ?? ""}</>;
  }
  return <>{intl.formatMessage(reason, { ...option.params })}</>;
}

/**
 * What an extension or option is for: the catalog's words for it, or the
 * builder's English while the catalog has none, as for an extension a
 * newer panel added.
 */
export function useOptionSummary(id: string, option: RuntimeOption): string {
  const intl = useIntl();
  return intl.messages[id] !== undefined ? intl.formatMessage({ id }) : (option.summary ?? "");
}
