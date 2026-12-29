import { useMatches, useNavigate } from "@tanstack/react-router";
import {
  BookOpen,
  Boxes,
  Clock,
  Contrast,
  FileSearch,
  History,
  House,
  Keyboard,
  ListChecks,
  ListTree,
  Monitor,
  Moon,
  Pencil,
  Play,
  Plus,
  Search,
  Settings,
  Sparkles,
  Sun,
  Trash2,
  Undo2,
} from "lucide-react";
import { Dialog as DialogPrimitive } from "radix-ui";
import { Fragment, useMemo, useState } from "react";
import { useIntl } from "react-intl";
import {
  Command,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
  CommandSeparator,
  CommandShortcut,
} from "@/design/components/ui/command";
import { DialogOverlay } from "@/design/components/ui/dialog";
import { useTheme } from "@/design/theme/provider";
import { addonIcon } from "./addon-icons";
import { addonEntryKey, addonScreenPath, useAddonEntries } from "./addons";
import { useChangeTracker } from "./changes/tracker";
import {
  askRank,
  type CommandEntry,
  type CommandSection,
  foundFloor,
  rankSections,
} from "./command-match";
import { useOnScreen } from "./contributions";
import { useGeneralPreferences } from "./general";
import { peopleKinds, useIdentityCommands } from "./identity/commands";
import { useSession } from "./identity/session";
import { messages } from "./messages";
import {
  moduleCommands,
  navEntries,
  resourceCommands,
  runContributed,
  useActiveModules,
  useModules,
  usePermission,
} from "./modules";
import { type PowerAction, powerCommands, powerPath } from "./power/commands";
import { commandMessages as cm, panelMessages } from "./screens/messages";
import { loadRecent } from "./screens/recent";
import {
  actionTitle,
  kindAt,
  kindNoun,
  kindPath,
  kindPlural,
  kindTitle,
  moduleName,
  resourcePath,
  resourceTitle,
  useKinds,
} from "./screens/resources/kinds";
import { useKindsFor } from "./screens/resources/operations";
import { useResource } from "./screens/resources/queries";
import { minSearch, useResourceSearch, useSettledText } from "./screens/search/api";
import { ownPagesFor } from "./settings/own-pages";
import { useShell } from "./shell-state";
import { ariaKeyShortcuts, ShortcutKeys } from "./shortcuts";

/** Words people may type for restarting the server and turning it off. */
const powerKeywords: Record<PowerAction, string[]> = {
  restart: ["reboot"],
  shut_down: ["power off", "turn off", "poweroff", "halt"],
};

/** Who may see the event timeline, as internal/api checks it. */
const eventReadPermission = "core.event.read";

/**
 * The resource the screen behind the bar shows: one of the generic
 * screens', by the address, or the one a module's own screen says it shows.
 */
function useShownResource() {
  const matches = useMatches();
  const params = (matches.at(-1)?.params ?? {}) as {
    module?: string;
    plural?: string;
    id?: string;
  };
  const kinds = useKinds().data ?? [];
  const onScreen = useOnScreen();
  const kind =
    params.module && params.plural ? kindAt(kinds, params.module, params.plural) : undefined;
  const resource = useResource(params.id ? kind : undefined, params.id);
  if (kind && resource.data && !resource.data.deletedAt) {
    return { kind, resource: resource.data };
  }
  const screenKind = onScreen?.resource ? kinds.find((k) => k.name === onScreen.kind) : undefined;
  return screenKind && onScreen?.resource && !onScreen.resource.deletedAt
    ? { kind: screenKind, resource: onScreen.resource }
    : null;
}

/** One of the bar's entries: its icon, its label, what shows beside it and its keys. */
function Entry({ entry }: { entry: CommandEntry }) {
  return (
    <CommandItem
      value={entry.key}
      onSelect={entry.onSelect}
      aria-keyshortcuts={entry.shortcut ? ariaKeyShortcuts(entry.shortcut) : undefined}
    >
      {entry.icon}
      <span className={entry.truncate ? "truncate" : "min-w-0"}>{entry.label}</span>
      {entry.detail ? (
        <>
          {" "}
          <span className="shrink-0 text-muted-foreground text-xs">{entry.detail}</span>
        </>
      ) : null}
      {entry.shortcut ? (
        <CommandShortcut>
          <ShortcutKeys keys={entry.shortcut} />
        </CommandShortcut>
      ) : null}
    </CommandItem>
  );
}

/**
 * The command bar (⌘K): go anywhere, every settings page included, find
 * resources of any kind, start a new one, run what the screen's resource
 * offers and the actions modules add, reach people and access and your own
 * account, open what was opened recently, undo the last change, change the
 * appearance, search the documentation, for what was typed when nothing
 * else matches it, and, with the assistant on, ask a question or run one of
 * its / commands from the same input. What matches what was typed comes
 * first, as command-match ranks it, and the groups follow their best
 * matches.
 */
export default function CommandBar() {
  const intl = useIntl();
  const shell = useShell();
  const navigate = useNavigate();
  const modules = useActiveModules();
  const allModules = useModules();
  const allowed = usePermission();
  const { session } = useSession();
  const tracker = useChangeTracker();
  const { preferences, setPreferences } = useTheme();
  const { preferences: general } = useGeneralPreferences();
  const [query, setQuery] = useState("");
  const assistant = shell.assistant;
  const slash = query.startsWith("/");
  const listable = useKindsFor("list").filter((k) => !peopleKinds.has(k.name));
  const creatable = useKindsFor("create").filter((k) => !peopleKinds.has(k.name));
  // Add-ons' commands, and the pages their navigation entries and
  // settings open.
  const addonEntries = useAddonEntries().filter(
    (e) => e.point === "ui.command" || e.point === "ui.nav" || e.point === "ui.settings",
  );
  const shown = useShownResource();
  const text = query.trim();
  const searching = !slash && text.length >= minSearch;
  // The panel is asked once typing settles, as the search screen does.
  const found = useResourceSearch(useSettledText(searching ? text : ""), 5);
  const kinds = useKinds().data ?? [];
  const recent = useMemo(
    () => (shell.commandOpen && general.rememberRecent ? loadRecent() : []),
    [shell.commandOpen, general.rememberRecent],
  );
  const close = () => {
    shell.setCommandOpen(false);
    setQuery("");
  };
  const go = (to: string) => {
    close();
    void navigate({ to });
  };
  const ask = (question: string) => {
    close();
    shell.ask(question);
  };
  const runCommand = (command: () => void | Promise<void>) => {
    close();
    runContributed(intl, command);
  };
  const searchDocs = (q?: string) => {
    close();
    shell.searchDocs(q);
  };
  const identity = useIdentityCommands(close);
  const settingsPages = modules.flatMap((m) =>
    (m.settings ?? [])
      .filter((p) => allowed(p.permission))
      .map((p) => ({ key: `${m.id}.${p.id}`, title: p.title, to: `/settings/${m.id}/${p.id}` })),
  );
  const moduleTitle = (id: string) =>
    moduleName(intl, allModules, id, panelMessages.resourcesPanel);
  const pages = [
    { to: "/jobs", label: messages.jobsAll, icon: ListChecks, show: true },
    {
      to: "/events",
      label: messages.eventsTitle,
      icon: History,
      show: allowed(eventReadPermission),
    },
    { to: "/changes", label: messages.changesTitle, icon: Undo2, show: true },
    { to: "/resources", label: messages.resourcesTitle, icon: Boxes, show: true },
    { to: "/search", label: messages.searchTitle, icon: FileSearch, show: true },
  ].filter((p) => p.show);
  const results = searching ? (found.data?.results ?? []) : [];
  const may = (operation: string) => (shown ? allowed(`${shown.kind.name}.${operation}`) : false);
  const shownName = shown ? resourceTitle(shown.kind, shown.resource, intl) : "";
  const shownPath = shown ? resourcePath(shown.kind, shown.resource.id) : "";
  const last = tracker.last;
  const modes = [
    { mode: "dark", label: panelMessages.commandDark, icon: Moon },
    { mode: "light", label: panelMessages.commandLight, icon: Sun },
    { mode: "system", label: panelMessages.commandSystem, icon: Monitor },
  ] as const;
  const contrast =
    preferences.contrast === "high"
      ? panelMessages.commandStandardContrast
      : panelMessages.commandHighContrast;

  // Every group in the order the bar shows them before anything is typed.
  const sections: CommandSection[] = [];
  if (assistant && text !== "") {
    sections.push({
      key: "assistant",
      heading: intl.formatMessage(panelMessages.commandAssistant),
      entries: [
        {
          key: "ask",
          label: intl.formatMessage(panelMessages.commandAsk, { question: query }),
          rank: askRank,
          icon: <Sparkles aria-hidden="true" />,
          onSelect: () => ask(query),
        },
      ],
    });
  }
  if (results.length > 0) {
    sections.push({
      key: "resources",
      heading: intl.formatMessage(cm.resources),
      entries: results.flatMap((r) => {
        const kind = kinds.find((k) => k.name === r.kind);
        return kind
          ? [
              {
                key: `found.${r.id}`,
                label: r.title,
                detail: kindTitle(intl, kind),
                keywords: [r.subtitle ?? "", r.id],
                floor: foundFloor,
                truncate: true,
                icon: <Search aria-hidden="true" />,
                onSelect: () => go(resourcePath(kind, r.id)),
              },
            ]
          : [];
      }),
      last: {
        key: "found.all",
        label: intl.formatMessage(cm.allResults, { q: text }),
        icon: <FileSearch aria-hidden="true" />,
        onSelect: () => {
          close();
          void navigate({ to: "/search", search: { q: text } });
        },
      },
    });
  }
  if (shown) {
    sections.push({
      key: "this",
      heading: intl.formatMessage(cm.thisResource, { name: shownName }),
      entries: [
        ...(may("update")
          ? [
              {
                key: "this.edit",
                label: intl.formatMessage(cm.edit, { name: shownName }),
                icon: <Pencil aria-hidden="true" />,
                onSelect: () => go(`${shownPath}/edit`),
              },
            ]
          : []),
        ...(shown.kind.actions ?? [])
          .filter((a) => may(a.name))
          .map((a) => ({
            key: `this.action.${a.name}`,
            label: actionTitle(intl, shown.kind, a),
            keywords: [shownName],
            icon: <Play aria-hidden="true" />,
            onSelect: () => {
              close();
              void navigate({ to: shownPath, search: { action: a.name } });
            },
          })),
        ...(may("delete")
          ? [
              {
                key: "this.delete",
                label: intl.formatMessage(cm.delete, { name: shownName }),
                icon: <Trash2 aria-hidden="true" />,
                onSelect: () => {
                  close();
                  void navigate({ to: shownPath, search: { action: "delete" } });
                },
              },
            ]
          : []),
        ...resourceCommands(modules, shown.kind.name, allowed).map((c) => ({
          key: `this.${c.key}`,
          label: intl.formatMessage(c.label, { name: shownName }),
          keywords: c.keywords,
          icon: c.icon ? <c.icon aria-hidden="true" /> : <Play aria-hidden="true" />,
          onSelect: () =>
            runCommand(() =>
              c.run({
                navigate: (to) => void navigate({ to }),
                kind: shown.kind.name,
                resource: shown.resource,
              }),
            ),
        })),
      ],
    });
  }
  sections.push(
    {
      key: "recent",
      heading: intl.formatMessage(cm.recent),
      entries: recent.map((r) => ({
        key: `recent.${r.path}`,
        label: r.title,
        detail: r.what,
        truncate: true,
        icon: <Clock aria-hidden="true" />,
        onSelect: () => go(r.path),
      })),
    },
    {
      key: "navigation",
      heading: intl.formatMessage(panelMessages.commandNavigation),
      entries: [
        {
          key: "go./",
          label: intl.formatMessage(messages.navHome),
          icon: <House aria-hidden="true" />,
          onSelect: () => go("/"),
        },
        ...navEntries(modules, intl, allowed).map((entry) => ({
          key: `go.${entry.module.id}.${entry.id}`,
          label: intl.formatMessage(entry.label),
          detail: intl.formatMessage(entry.module.name),
          icon: <entry.icon aria-hidden="true" />,
          onSelect: () => go(entry.href),
        })),
        ...pages.map((p) => ({
          key: `go.${p.to}`,
          label: intl.formatMessage(p.label),
          icon: <p.icon aria-hidden="true" />,
          onSelect: () => go(p.to),
        })),
        ...listable.map((kind) => ({
          key: `list.${kind.name}`,
          label: kindPlural(intl, kind),
          detail: moduleTitle(kind.module),
          icon: <ListTree aria-hidden="true" />,
          onSelect: () => go(kindPath(kind)),
        })),
      ],
    },
    ...identity,
    {
      key: "actions",
      heading: intl.formatMessage(panelMessages.commandActions),
      entries: [
        ...(last
          ? [
              {
                key: "undo",
                label: intl.formatMessage(cm.undoLast, { title: last.title }),
                icon: <Undo2 aria-hidden="true" />,
                onSelect: () => {
                  close();
                  void tracker.undo(last.id);
                },
              },
            ]
          : []),
        ...creatable.map((kind) => ({
          key: `new.${kind.name}`,
          label: intl.formatMessage(cm.create, { kind: kindNoun(intl, kind) }),
          icon: <Plus aria-hidden="true" />,
          onSelect: () => go(`${kindPath(kind)}/new`),
        })),
        ...moduleCommands(modules, allowed).map((c) => ({
          key: `run.${c.key}`,
          label: intl.formatMessage(c.label),
          keywords: c.keywords,
          shortcut: c.shortcut,
          icon: c.icon ? <c.icon aria-hidden="true" /> : undefined,
          onSelect: () => runCommand(() => c.run({ navigate: (to) => void navigate({ to }) })),
        })),
      ],
    },
    {
      key: "addons",
      heading: intl.formatMessage(panelMessages.addonsHeading),
      entries: addonEntries.map((entry) => {
        const Icon = addonIcon(entry.ui.icon);
        return {
          key: `addon.${addonEntryKey(entry)}`,
          label: entry.ui.label,
          detail: entry.label,
          icon: <Icon aria-hidden="true" />,
          onSelect: () => go(addonScreenPath(entry)),
        };
      }),
    },
    {
      key: "settings",
      heading: intl.formatMessage(panelMessages.commandSettings),
      entries: [
        {
          key: "settings",
          label: intl.formatMessage(messages.navSettings),
          icon: <Settings aria-hidden="true" />,
          onSelect: () => go("/settings"),
        },
        ...ownPagesFor(session, allowed).map((p) => ({
          key: `settings.${p.to}`,
          label: intl.formatMessage(p.title),
          detail: intl.formatMessage(messages.navSettings),
          keywords: p.keywords,
          icon: <p.icon aria-hidden="true" />,
          onSelect: () => go(p.to),
        })),
        ...powerCommands
          .filter((c) => allowed(c.permission))
          .map((c) => ({
            key: `power.${c.action}`,
            label: intl.formatMessage(c.label),
            keywords: powerKeywords[c.action],
            icon: <c.icon aria-hidden="true" />,
            onSelect: () => {
              close();
              void navigate({ to: powerPath, search: { action: c.action } });
            },
          })),
        ...settingsPages.map((p) => ({
          key: `settings.${p.key}`,
          label: intl.formatMessage(p.title),
          icon: <Settings aria-hidden="true" />,
          onSelect: () => go(p.to),
        })),
        ...modes
          .filter((m) => m.mode !== preferences.mode)
          .map((m) => ({
            key: `mode.${m.mode}`,
            label: intl.formatMessage(m.label),
            icon: <m.icon aria-hidden="true" />,
            onSelect: () => {
              setPreferences({ mode: m.mode });
              close();
            },
          })),
        {
          key: "contrast",
          label: intl.formatMessage(contrast),
          icon: <Contrast aria-hidden="true" />,
          onSelect: () => {
            setPreferences({ contrast: preferences.contrast === "high" ? "standard" : "high" });
            close();
          },
        },
        {
          key: "jobs",
          label: intl.formatMessage(messages.jobsOpen),
          shortcut: "mod+j",
          icon: <ListChecks aria-hidden="true" />,
          onSelect: () => {
            close();
            shell.setJobsOpen(true);
          },
        },
        {
          key: "shortcuts",
          label: intl.formatMessage(messages.shortcutsTitle),
          shortcut: "shift+?",
          icon: <Keyboard aria-hidden="true" />,
          onSelect: () => {
            close();
            shell.setShortcutsOpen(true);
          },
        },
        {
          key: "docs",
          label: intl.formatMessage(messages.helpSearch),
          icon: <BookOpen aria-hidden="true" />,
          onSelect: () => searchDocs(),
        },
      ],
    },
  );
  const ranked = rankSections(query, sections);
  // Nothing at all matches what was typed. The documentation's search is
  // offered then only: an offer that is always there would come before
  // what matches and take Enter from it.
  const nothing = text !== "" && ranked.length === 0;
  const slashCommands =
    slash && assistant
      ? [
          ...(assistant.slashCommands ?? []),
          ...modules.flatMap((m) => m.slashCommands ?? []),
        ].filter((c) => `/${c.name}`.startsWith(query.split(" ")[0] ?? ""))
      : [];
  const empty = (
    <div role="presentation" className="py-6 text-center text-muted-foreground text-sm">
      {intl.formatMessage(panelMessages.commandEmpty)}
    </div>
  );

  return (
    <DialogPrimitive.Root
      open={shell.commandOpen}
      onOpenChange={(open) => {
        shell.setCommandOpen(open);
        if (!open) {
          setQuery("");
        }
      }}
    >
      <DialogPrimitive.Portal>
        <DialogOverlay />
        <DialogPrimitive.Content
          className="data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0 fixed start-1/2 top-[12dvh] z-50 w-[calc(100%-2rem)] max-w-xl overflow-hidden rounded-xl border border-border bg-popover shadow-lg transition-none duration-(--rs-motion-fast) data-[state=closed]:animate-out data-[state=open]:animate-in ltr:-translate-x-1/2 rtl:translate-x-1/2"
          aria-describedby={undefined}
        >
          <DialogPrimitive.Title className="sr-only">
            {intl.formatMessage(panelMessages.commandLabel)}
          </DialogPrimitive.Title>
          {/* The bar ranks what matches itself: cmdk's own filter matches
              letters scattered anywhere and keeps its groups in place. */}
          <Command label={intl.formatMessage(panelMessages.commandLabel)} shouldFilter={false}>
            <CommandInput
              value={query}
              onValueChange={setQuery}
              placeholder={intl.formatMessage(
                assistant
                  ? panelMessages.commandPlaceholder
                  : panelMessages.commandPlaceholderNoAssistant,
              )}
            />
            <CommandList label={intl.formatMessage(panelMessages.commandResults)}>
              {slash && assistant ? (
                slashCommands.length > 0 ? (
                  <CommandGroup heading={intl.formatMessage(panelMessages.commandAssistant)}>
                    {slashCommands.map((c) => (
                      <CommandItem
                        key={c.name}
                        value={`/${c.name}`}
                        onSelect={() => ask(query.startsWith(`/${c.name}`) ? query : `/${c.name} `)}
                      >
                        <Sparkles aria-hidden="true" />
                        <span className="font-mono">/{c.name}</span>{" "}
                        <span className="text-muted-foreground">
                          {intl.formatMessage(c.description)}
                        </span>
                      </CommandItem>
                    ))}
                  </CommandGroup>
                ) : (
                  empty
                )
              ) : (
                <>
                  {ranked.map((section) => (
                    <Fragment key={section.key}>
                      {section.key === "settings" && text === "" ? <CommandSeparator /> : null}
                      <CommandGroup heading={section.heading}>
                        {section.entries.map((entry) => (
                          <Entry key={entry.key} entry={entry} />
                        ))}
                        {section.last ? <Entry entry={section.last} /> : null}
                      </CommandGroup>
                    </Fragment>
                  ))}
                  {nothing ? empty : null}
                  {nothing && searching ? (
                    <CommandGroup heading={intl.formatMessage(cm.docs)}>
                      <Entry
                        entry={{
                          key: "docs.search",
                          label: intl.formatMessage(cm.docsFor, { q: text }),
                          icon: <BookOpen aria-hidden="true" />,
                          onSelect: () => searchDocs(text),
                        }}
                      />
                    </CommandGroup>
                  ) : null}
                </>
              )}
            </CommandList>
          </Command>
        </DialogPrimitive.Content>
      </DialogPrimitive.Portal>
    </DialogPrimitive.Root>
  );
}
