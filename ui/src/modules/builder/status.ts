import { useIntl } from "react-intl";
import type { Recipe } from "./api";
import { m } from "./messages";

const phases = {
  pending: m("builder.phase.pending"),
  applying: m("builder.phase.applying"),
  ready: m("builder.phase.ready"),
  degraded: m("builder.phase.degraded"),
  failed: m("builder.phase.failed"),
  deleting: m("builder.phase.deleting"),
} as const;

type Phase = NonNullable<NonNullable<Recipe["status"]>["phase"]>;

/** Names a recipe's phase in the person's language. */
export function usePhaseLabel(): (phase: Phase | undefined) => string {
  const intl = useIntl();
  return (phase) => intl.formatMessage(phase ? phases[phase] : m("builder.phase.unknown"));
}
