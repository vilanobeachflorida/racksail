import type { ReactNode } from "react";
import { useIntl } from "react-intl";
import { isOn, useModuleStates } from "@/app/modules";
import { ScreenMessages, ScreenSkeleton } from "@/app/screens/catalog";
import type { Kind } from "@/app/screens/resources/kinds";
import { ModuleOff } from "@/app/screens/resources/layout";
import { Badge } from "@/design/components/ui/display";
import { ErrorState } from "@/design/components/ui/states";
import { type Migration, type Stage, useMigrationKind, type Warning } from "./api";
import { MigrationMessages } from "./i18n";
import { m } from "./m";

/** A migration screen: the screens' words, the module on, and the kind described. */
export function MigrationScreen({ children }: { children: (kind: Kind) => ReactNode }) {
  return (
    <ScreenMessages>
      <MigrationMessages>
        <WithKind>{children}</WithKind>
      </MigrationMessages>
    </ScreenMessages>
  );
}

function WithKind({ children }: { children: (kind: Kind) => ReactNode }) {
  const intl = useIntl();
  const states = useModuleStates();
  const { kind, pending, error } = useMigrationKind();
  if (!isOn(states, "migration")) {
    return <ModuleOff module="migration" />;
  }
  if (pending) {
    return <ScreenSkeleton />;
  }
  if (!kind) {
    return (
      <ErrorState
        title={intl.formatMessage(m("migration.kinds.migration.plural"))}
        {...(error ? { error } : {})}
      />
    );
  }
  return <>{children(kind)}</>;
}

const stageWords = {
  new: m("migration.stage.new"),
  scanned: m("migration.stage.scanned"),
  synced: m("migration.stage.synced"),
  imported: m("migration.stage.imported"),
  cutover: m("migration.stage.cutover"),
  finished: m("migration.stage.finished"),
  rolled_back: m("migration.stage.rolled_back"),
} as const;

const workWords = {
  scan: m("migration.work.scan"),
  sync: m("migration.work.sync"),
  load: m("migration.work.load"),
  prepare_cutover: m("migration.work.prepare_cutover"),
  cutover: m("migration.work.cutover"),
  catch_up: m("migration.work.catch_up"),
  finish: m("migration.work.finish"),
  rollback: m("migration.work.rollback"),
} as const;

/** Where a migration is, as a badge: status colors only for how it went. */
export function StageBadge({ stage }: { stage: Stage | undefined }) {
  const intl = useIntl();
  const s = stage ?? "new";
  return (
    <Badge variant={s === "finished" ? "success" : s === "rolled_back" ? "warning" : "neutral"}>
      {intl.formatMessage(stageWords[s])}
    </Badge>
  );
}

/** What a migration's job does now, in words. */
export function useWork(): (m: Migration) => string | null {
  const intl = useIntl();
  return (mig) => {
    const work = mig.status?.work;
    if (!mig.status?.job || !work) {
      return null;
    }
    const words = workWords[work as keyof typeof workWords];
    return intl.formatMessage(m("migration.working"), {
      work: words ? intl.formatMessage(words) : work,
    });
  };
}

const warningWords = {
  account_name: m("migration.warning.account_name"),
  account_taken: m("migration.warning.account_taken"),
  account_twice: m("migration.warning.account_twice"),
  module_off: m("migration.warning.module_off"),
  no_importer: m("migration.warning.no_importer"),
  htaccess_apache: m("migration.warning.htaccess_apache"),
  nothing_selected: m("migration.warning.nothing_selected"),
} as const;

/** A plan's warning in the person's words, or the English the source wrote. */
export function useWarningText(): (w: Warning) => string {
  const intl = useIntl();
  return (w) => {
    const words = warningWords[w.code as keyof typeof warningWords];
    return words ? intl.formatMessage(words, w.params ?? {}) : w.message;
  };
}
