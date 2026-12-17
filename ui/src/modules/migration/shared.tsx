import type { ReactNode } from "react";
import { useIntl } from "react-intl";
import { isOn, useModuleStates, useModules } from "@/app/modules";
import { ScreenMessages, ScreenSkeleton } from "@/app/screens/catalog";
import type { Kind } from "@/app/screens/resources/kinds";
import { ModuleOff } from "@/app/screens/resources/layout";
import { Badge } from "@/design/components/ui/display";
import { ErrorState } from "@/design/components/ui/states";
import {
  type ItemNote,
  type Migration,
  type SourceInfo,
  type Stage,
  useMigrationKind,
  type Warning,
} from "./api";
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
  const { kind, pending, error, refetch } = useMigrationKind();
  if (!isOn(states, "migration")) {
    return <ModuleOff module="migration" />;
  }
  if (pending) {
    return <ScreenSkeleton />;
  }
  if (!kind) {
    return (
      <ErrorState
        title={intl.formatMessage(m("migration.list.loadFailed"))}
        headingLevel={1}
        onRetry={refetch}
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
  owner_taken: m("migration.warning.owner_taken"),
  module_off: m("migration.warning.module_off"),
  no_importer: m("migration.warning.no_importer"),
  item_left_out: m("migration.warning.item_left_out"),
  htaccess_apache: m("migration.warning.htaccess_apache"),
  htaccess_unread: m("migration.warning.htaccess_unread"),
  htaccess_passwords: m("migration.warning.htaccess_passwords"),
  htaccess_passwords_off: m("migration.warning.htaccess_passwords_off"),
  htaccess_password_by_hand: m("migration.warning.htaccess_password_by_hand"),
  htaccess_password_outside: m("migration.warning.htaccess_password_outside"),
  htaccess_password_unbound: m("migration.warning.htaccess_password_unbound"),
  htaccess_password_limit: m("migration.warning.htaccess_password_limit"),
  nothing_selected: m("migration.warning.nothing_selected"),
  transfer_unsupported: m("migration.warning.transfer_unsupported"),
  vm_lan_nat: m("migration.warning.vm_lan_nat"),
  vm_account_nat: m("migration.warning.vm_account_nat"),
} as const;

/** What an importer made otherwise than the source has it, by its code. */
const noteWords = {
  app_folder_missing: m("migration.note.app_folder_missing"),
  vm_lan_nat: m("migration.note.vm_lan_nat"),
  vm_account_nat: m("migration.note.vm_account_nat"),
} as const;

/** An import's note in the person's words, or the English the importer wrote. */
export function useNoteText(): (n: ItemNote) => string {
  const intl = useIntl();
  return (n) => {
    const words = noteWords[n.code as keyof typeof noteWords];
    return words ? intl.formatMessage(words, n.params ?? {}) : n.message;
  };
}

/** Why a transfer can't be copied here, by the code the server gives. */
const unsupportedWords = {
  download_directory: m("migration.unsupported.download_directory"),
  no_download: m("migration.unsupported.no_download"),
  no_archive: m("migration.unsupported.no_archive"),
  no_place: m("migration.unsupported.no_place"),
  storage_off: m("migration.unsupported.storage_off"),
  mounted_by_hand: m("migration.unsupported.mounted_by_hand"),
  method: m("migration.unsupported.method"),
} as const;

/** The runtimes a site runs on, in the person's words. */
export const runtimeWords = {
  php: m("migration.runtime.php"),
  static: m("migration.runtime.static"),
  node: m("migration.runtime.node"),
  python: m("migration.runtime.python"),
  ruby: m("migration.runtime.ruby"),
} as const;

const sourceWords = {
  cpanel: {
    title: m("migration.source.cpanel.title"),
    description: m("migration.source.cpanel.description"),
  },
  cwp: {
    title: m("migration.source.cwp.title"),
    description: m("migration.source.cwp.description"),
  },
  directadmin: {
    title: m("migration.source.directadmin.title"),
    description: m("migration.source.directadmin.description"),
  },
  hestiacp: {
    title: m("migration.source.hestiacp.title"),
    description: m("migration.source.hestiacp.description"),
  },
  plesk: {
    title: m("migration.source.plesk.title"),
    description: m("migration.source.plesk.description"),
  },
  ssh: {
    title: m("migration.source.ssh.title"),
    description: m("migration.source.ssh.description"),
  },
  unraid: {
    title: m("migration.source.unraid.title"),
    description: m("migration.source.unraid.description"),
  },
} as const;

/**
 * A source's name and what it brings over: in the person's words for the
 * sources Racksail comes with, and as an add-on's importer says it
 * otherwise, since only the add-on knows its own.
 */
export function useSourceText(): (s: SourceInfo) => { title: string; description: string } {
  const intl = useIntl();
  return (s) => {
    const words = s.owner ? undefined : sourceWords[s.name as keyof typeof sourceWords];
    if (!words) {
      return { title: s.title, description: s.description };
    }
    return {
      title: intl.formatMessage(words.title),
      description: intl.formatMessage(words.description),
    };
  };
}

const itemWords = {
  pool: m("migration.item.pool"),
  plan: m("migration.item.plan"),
  dns_zone: m("migration.item.dns_zone"),
  certificate: m("migration.item.certificate"),
  database: m("migration.item.database"),
  database_user: m("migration.item.database_user"),
  mail_domain: m("migration.item.mail_domain"),
  mailbox: m("migration.item.mailbox"),
  mail_alias: m("migration.item.mail_alias"),
  autoresponder: m("migration.item.autoresponder"),
  site: m("migration.item.site"),
  cron_job: m("migration.item.cron_job"),
  sftp_user: m("migration.item.sftp_user"),
  share_user: m("migration.item.share_user"),
  share_group: m("migration.item.share_group"),
  share: m("migration.item.share"),
  app: m("migration.item.app"),
  vm: m("migration.item.vm"),
} as const;

/** Item types in the person's words, as a plural noun, such as "DNS zones". */
export function useItemWords(): (type: string) => string {
  const intl = useIntl();
  return (type) => {
    const words = itemWords[type as keyof typeof itemWords];
    return words ? intl.formatMessage(words) : type;
  };
}

const dataWords = {
  files: m("migration.data.files"),
  dump: m("migration.data.dump"),
  mail: m("migration.data.mail"),
  password: m("migration.data.password"),
  disks: m("migration.data.disks"),
} as const;

const methodWords = {
  rsync: m("migration.method.rsync"),
  dump: m("migration.method.dump"),
  imap: m("migration.method.imap"),
  download: m("migration.method.download"),
  archive: m("migration.method.archive"),
  mounted: m("migration.method.mounted"),
  adopt: m("migration.method.adopt"),
  mount: m("migration.method.mount"),
} as const;

/** The name of a piece of an item's data, in the person's words. */
function dataName(intl: ReturnType<typeof useIntl>, data: string): string {
  const name = data.startsWith("htpasswd-") ? "password" : data;
  const d = dataWords[name as keyof typeof dataWords];
  return d ? intl.formatMessage(d) : data;
}

/** How a piece of data is copied, in the person's words, or the method's name. */
function methodName(intl: ReturnType<typeof useIntl>, method: string): string {
  const how = methodWords[method as keyof typeof methodWords];
  return how ? intl.formatMessage(how) : method;
}

/** A piece of an item's data and how it is copied, in the person's words. */
export function useDataWords(): (data: string, method?: string) => string {
  const intl = useIntl();
  return (data, method) => {
    const what = dataName(intl, data);
    return method
      ? intl.formatMessage(m("migration.data.copiedBy"), { what, how: methodName(intl, method) })
      : what;
  };
}

/** A module's name, as the panel calls it. */
export function useModuleTitle(): (id: string) => string {
  const intl = useIntl();
  const modules = useModules();
  return (id) => {
    const ui = modules.find((mod) => mod.id === id);
    return ui ? intl.formatMessage(ui.name) : id;
  };
}

/** A plan's warning in the person's words, or the English the source wrote. */
export function useWarningText(): (w: Warning) => string {
  const intl = useIntl();
  const items = useItemWords();
  const moduleTitle = useModuleTitle();
  return (w) => {
    const words = warningWords[w.code as keyof typeof warningWords];
    if (!words) {
      return w.message;
    }
    const params: Record<string, string> = { ...(w.params ?? {}) };
    if (params.type) {
      params.type = items(params.type);
    }
    if (params.types) {
      params.types = intl.formatList(params.types.split(", ").map(items));
    }
    if (params.module) {
      params.module = moduleTitle(params.module);
    }
    const runtime = params.runtime
      ? runtimeWords[params.runtime as keyof typeof runtimeWords]
      : undefined;
    if (runtime) {
      params.runtime = intl.formatMessage(runtime);
    }
    if (w.code === "transfer_unsupported") {
      // The reason in words from its code, with what it names; the
      // server's English when the code is one these screens don't know.
      const why = unsupportedWords[params.why as keyof typeof unsupportedWords];
      params.reason = why ? intl.formatMessage(why, params) : (params.reason ?? "");
      params.data = dataName(intl, params.data ?? "");
      params.method = methodName(intl, params.method ?? "");
    }
    return intl.formatMessage(words, params);
  };
}
