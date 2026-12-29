import { act, cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { FolderOpen, Globe, Sparkles, Upload } from "lucide-react";
import { useIntl } from "react-intl";
import { afterEach, describe, expect, it, vi } from "vitest";
import { shellMessages } from "@/lib/i18n";
import type { Messages } from "@/lib/messages";
import type {
  AssistantPanelProps,
  ModuleRest,
  ModuleStart,
  ModuleUI,
  ResourceContext,
} from "@/modules/types";
import { allowConsole } from "@/test/console";
import { fakeApi, json, renderShell } from "@/test/render";
import { webhook, webhookKind } from "@/test/resources";
import { createModuleRests } from "./module-rests";
import { dockQuery } from "./shell-state";

const realMatchMedia = window.matchMedia;
afterEach(() => {
  window.matchMedia = realMatchMedia;
  // jsdom has no idle callbacks; holdIdle gives a test its own, which what
  // unmounts cancels with before they go.
  cleanup();
  Reflect.deleteProperty(window, "requestIdleCallback");
  Reflect.deleteProperty(window, "cancelIdleCallback");
});

/**
 * Keeps what waits for the browser to have nothing else to do waiting
 * until the test says it has.
 */
function holdIdle() {
  const waiting = new Map<number, IdleRequestCallback>();
  let last = 0;
  window.requestIdleCallback = (run) => {
    last += 1;
    waiting.set(last, run);
    return last;
  };
  window.cancelIdleCallback = (id) => {
    waiting.delete(id);
  };
  return {
    /**
     * Runs what has waited so far, as the browser does once it's idle. The
     * callback is async so that React is told it runs in a test until what
     * it set off has been rendered, which a sync one stops telling it at once.
     */
    settle: () =>
      act(async () => {
        for (const [id, run] of [...waiting]) {
          waiting.delete(id);
          run({ didTimeout: false, timeRemaining: () => 50 });
        }
      }),
  };
}

/** Makes the screen as wide as one the assistant's dock shows beside the content on. */
function wideScreen() {
  window.matchMedia = (query: string) =>
    ({
      ...realMatchMedia(query),
      matches: query === dockQuery || query === "(min-width: 48rem)",
    }) as MediaQueryList;
}

function deferred<T>() {
  let resolve: (value: T) => void = () => {};
  const promise = new Promise<T>((r) => {
    resolve = r;
  });
  return { promise, resolve };
}

function Words({ id }: { id: string }) {
  const intl = useIntl();
  return <p>{intl.formatMessage({ id })}</p>;
}

const start: Messages = {
  ...shellMessages,
  "files.name": "Files",
  "files.nav": "Browse files",
  "files.card": "Recent files",
};

const restWords: Messages = {
  "files.description": "The files of sites and accounts.",
  "files.screen": "Every file there is",
  "files.cardBody": "Three files changed today",
  "files.upload": "Upload files",
  "files.tab": "Files",
  "files.tabBody": "The files of {kind}",
  "files.open": "Open the files of {name}",
  "files.settings": "File settings",
  "files.settingsBody": "How files are kept",
  "files.section": "Files on the notifications page",
  "files.sectionBody": "Who hears about files",
  "files.inbox": "Open the folder",
  "files.overlay": "Files are moving",
  "files.hint": "Files: what sites keep",
};

const runOpen = vi.fn();

const rest: ModuleRest = {
  description: { id: "files.description" },
  icon: FolderOpen,
  commands: [
    {
      id: "upload",
      label: { id: "files.upload" },
      icon: Upload,
      start: true,
      run: ({ navigate }) => navigate("/files"),
    },
  ],
  tabs: [
    {
      id: "files",
      kinds: ["*"],
      title: { id: "files.tab" },
      tab: async () => ({
        default: ({ kind }: ResourceContext) => {
          const intl = useIntl();
          return <p>{intl.formatMessage({ id: "files.tabBody" }, { kind })}</p>;
        },
      }),
    },
  ],
  resourceCommands: [{ id: "open", kinds: ["*"], label: { id: "files.open" }, run: runOpen }],
  settings: [
    {
      id: "general",
      title: { id: "files.settings" },
      page: async () => ({ default: () => <Words id="files.settingsBody" /> }),
    },
  ],
  settingsSections: [
    {
      id: "notify",
      page: "notifications",
      title: { id: "files.section" },
      section: async () => ({ default: () => <Words id="files.sectionBody" /> }),
    },
  ],
  inbox: [
    {
      source: "*",
      codes: ["*"],
      actions: () => [{ id: "open", label: { id: "files.inbox" }, run: () => {} }],
    },
  ],
  overlays: [
    { id: "moving", overlay: async () => ({ default: () => <Words id="files.overlay" /> }) },
  ],
  assistantHints: [{ id: "files", description: { id: "files.hint" } }],
};

/** A module whose rest loads when the test says so. */
function filesModule() {
  const loaded = deferred<void>();
  const entry: ModuleStart = {
    id: "files",
    name: { id: "files.name" },
    nav: [{ id: "browse", label: { id: "files.nav" }, icon: FolderOpen, to: "/" }],
    routes: [
      {
        path: "/",
        title: { id: "files.nav" },
        screen: async () => ({ default: () => <Words id="files.screen" /> }),
      },
    ],
    homeCards: [
      {
        id: "recent",
        title: { id: "files.card" },
        card: async () => ({ default: () => <Words id="files.cardBody" /> }),
      },
    ],
    rest: async () => {
      await loaded.promise;
      return { default: rest };
    },
  };
  const asked = vi.fn();
  const rests = createModuleRests([entry], async (ids) => {
    asked(ids);
    await loaded.promise;
    return restWords;
  });
  return {
    entry,
    rests,
    asked,
    /** Lets the rest arrive. */
    arrive: async () => {
      await act(async () => loaded.resolve());
    },
  };
}

describe("a module's rest", () => {
  it("loads after the first screen, which shows without it", async () => {
    const files = filesModule();
    renderShell({ modules: [files.entry], rests: files.rests, messages: start });
    // The sidebar and the home screen show with the module's start alone.
    expect(await screen.findByRole("link", { name: "Browse files" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Quick actions" })).toBeInTheDocument();
    expect(screen.queryByText("Three files changed today")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Upload files" })).not.toBeInTheDocument();
    await waitFor(() => expect(files.asked).toHaveBeenCalledWith(["files"]));
    await files.arrive();
    // Then the module's card and its commands show, with their words.
    expect(await screen.findByText("Three files changed today")).toBeInTheDocument();
    expect(await screen.findByRole("button", { name: "Upload files" })).toBeInTheDocument();
  });

  it("is what a module's screen waits for", async () => {
    const files = filesModule();
    renderShell({ modules: [files.entry], rests: files.rests, messages: start, path: "/files" });
    await waitFor(() => expect(files.asked).toHaveBeenCalled());
    expect(screen.queryByText("Every file there is")).not.toBeInTheDocument();
    await files.arrive();
    expect(await screen.findByText("Every file there is")).toBeInTheDocument();
    expect(document.title).toContain("Browse files");
  });

  it("brings its settings pages, which open from a link, and its sections", async () => {
    const files = filesModule();
    renderShell({
      modules: [files.entry],
      rests: files.rests,
      messages: start,
      path: "/settings/files/general",
    });
    await waitFor(() => expect(files.asked).toHaveBeenCalled());
    expect(screen.queryByText("How files are kept")).not.toBeInTheDocument();
    await files.arrive();
    expect(await screen.findByText("How files are kept")).toBeInTheDocument();
    const crumbs = screen.getByRole("navigation", { name: "Where you are" });
    expect(within(crumbs).getByText("File settings")).toBeInTheDocument();
    expect(document.title).toContain("File settings");
  });

  it("brings the sections it adds to the panel's settings pages", async () => {
    const files = filesModule();
    renderShell({
      modules: [files.entry],
      rests: files.rests,
      messages: start,
      path: "/settings/notifications",
    });
    await waitFor(() => expect(files.asked).toHaveBeenCalled());
    await files.arrive();
    const section = await screen.findByRole("region", { name: "Files on the notifications page" });
    expect(await within(section).findByText("Who hears about files")).toBeInTheDocument();
  });

  it("lists its settings pages on the settings screen", async () => {
    const files = filesModule();
    renderShell({ modules: [files.entry], rests: files.rests, messages: start, path: "/settings" });
    await waitFor(() => expect(files.asked).toHaveBeenCalled());
    await files.arrive();
    expect(await screen.findByRole("link", { name: /File settings/ })).toBeInTheDocument();
  });

  it("is in the command bar as soon as it opens", async () => {
    const user = userEvent.setup();
    const files = filesModule();
    renderShell({ modules: [files.entry], rests: files.rests, messages: start });
    await screen.findByRole("link", { name: "Browse files" });
    await user.keyboard("{Control>}k{/Control}");
    // The command bar waits for every module's commands.
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    await files.arrive();
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByRole("option", { name: /Upload files/ })).toBeInTheDocument();
  });

  it("brings the tabs and commands it adds to a resource's page", async () => {
    const user = userEvent.setup();
    const files = filesModule();
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds: [webhookKind] }),
      "GET /api/v1/kinds/core.webhook": () => json(webhookKind),
      "GET /api/v1/core/webhooks/whk_01jq0000000000000000000001": () => json(webhook()),
      "GET /api/v1/core/webhooks/whk_01jq0000000000000000000001/history": () =>
        json({ versions: [] }),
      "GET /api/v1/changesets": () => json({ changeSets: [] }),
      "GET /api/v1/events": () => json({ events: [] }),
      "GET /api/v1/jobs": () => json({ jobs: [] }),
    });
    renderShell({
      modules: [files.entry],
      rests: files.rests,
      messages: start,
      api,
      path: "/core/webhooks/whk_01jq0000000000000000000001",
    });
    await waitFor(() => expect(files.asked).toHaveBeenCalled());
    await files.arrive();
    const tab = await screen.findByRole("tab", { name: "Files" });
    await user.click(tab);
    expect(await screen.findByText("The files of core.webhook")).toBeInTheDocument();
    await user.keyboard("{Control>}k{/Control}");
    const dialog = await screen.findByRole("dialog");
    await user.click(await within(dialog).findByRole("option", { name: /Open the files of/ }));
    expect(runOpen).toHaveBeenCalled();
  });

  it("brings its inbox actions, which the inbox waits for when it has items", async () => {
    const files = filesModule();
    const api = fakeApi({
      "GET /api/v1/inbox": () =>
        json({
          items: [
            {
              id: "i1",
              source: "core",
              code: "update_available",
              severity: "notice",
              title: "An update is ready",
              time: new Date().toISOString(),
            },
          ],
          dismissed: 0,
          checking: [],
          unavailable: [],
        }),
    });
    renderShell({ modules: [files.entry], rests: files.rests, messages: start, api });
    await screen.findByRole("link", { name: "Browse files" });
    expect(screen.queryByText("An update is ready")).not.toBeInTheDocument();
    await files.arrive();
    expect(await screen.findByText(/An update is ready/)).toBeInTheDocument();
    expect(await screen.findByRole("button", { name: /Open the folder/ })).toBeInTheDocument();
  });

  it("shows what it puts in front of every screen once it has loaded", async () => {
    const files = filesModule();
    renderShell({ modules: [files.entry], rests: files.rests, messages: start });
    await screen.findByRole("link", { name: "Browse files" });
    expect(screen.queryByText("Files are moving")).not.toBeInTheDocument();
    await files.arrive();
    expect(await screen.findByText("Files are moving")).toBeInTheDocument();
  });

  it("brings its hints to the assistant, which offers them on its screens", async () => {
    wideScreen();
    const user = userEvent.setup();
    const files = filesModule();
    renderShell({
      modules: [files.entry, assistantModule],
      rests: files.rests,
      messages: { ...start, ...assistantWords },
    });
    const dock = await screen.findByRole("complementary", { name: "Assistant" });
    const offered = await within(dock).findByRole("list", { name: "What to ask about" });
    // The module's screen waits for the rest, and the assistant has nothing
    // of the module's to offer until the rest brings its hints.
    await user.click(screen.getByRole("link", { name: "Browse files" }));
    await waitFor(() => expect(files.asked).toHaveBeenCalled());
    expect(within(offered).queryAllByRole("listitem")).toHaveLength(0);
    await files.arrive();
    expect(await screen.findByText("Every file there is")).toBeInTheDocument();
    expect(within(offered).getByRole("listitem")).toHaveTextContent("Files: what sites keep");
  });
});

/** The assistant's panel, listing the hints the shell gives it. */
function HintsPanel({ hints = [] }: AssistantPanelProps) {
  const intl = useIntl();
  return (
    <ul aria-label="What to ask about">
      {hints.map((hint) => (
        <li key={hint.key}>{intl.formatMessage(hint.description)}</li>
      ))}
    </ul>
  );
}

const assistantModule: ModuleUI = {
  id: "ai",
  name: { id: "ai.name" },
  description: { id: "ai.description" },
  icon: Sparkles,
  assistant: { panel: async () => ({ default: HintsPanel }) },
};

const assistantWords: Messages = {
  "ai.name": "Assistant",
  "ai.description": "Answers questions about the server.",
};

/** The files module's start, with its rest loaded by load. */
function filesWith(load: ModuleStart["rest"]): ModuleStart {
  return { ...filesModule().entry, rest: load };
}

describe("loading the rests", () => {
  it("tries a rest again once its load has failed", async () => {
    const load = vi
      .fn<ModuleStart["rest"]>()
      .mockRejectedValueOnce(new Error("The connection dropped"))
      .mockResolvedValue({ default: rest });
    const words = vi
      .fn<(ids: readonly string[]) => Promise<Messages>>()
      .mockResolvedValueOnce(restWords)
      .mockRejectedValueOnce(new Error("The words didn't load"))
      .mockResolvedValue(restWords);
    const rests = createModuleRests([filesWith(load)], words);
    await expect(rests.load(["files"])).rejects.toThrow("The connection dropped");
    expect(rests.current().rests.has("files")).toBe(false);
    // The rest's words failing fails the load too.
    await expect(rests.load(["files"])).rejects.toThrow("The words didn't load");
    expect(rests.current().rests.has("files")).toBe(false);
    // What asks at the same time shares one load.
    await Promise.all([rests.load(["files"]), rests.load(["files"])]);
    expect(load).toHaveBeenCalledTimes(3);
    expect(words).toHaveBeenCalledTimes(3);
    expect(rests.current().rests.get("files")).toBe(rest);
    expect(rests.current().words).toEqual(restWords);
    // Once loaded, it isn't asked for again.
    await rests.load(["files"]);
    expect(load).toHaveBeenCalledTimes(3);
  });

  it("puts a rest that fails to load in the screen's place, whose retry loads it again", async () => {
    const user = userEvent.setup();
    allowConsole(/The panel couldn't be reached/, /Error in route match: \/\//);
    let reachable = false;
    const load = vi.fn(async () => {
      if (!reachable) {
        throw new Error("The panel couldn't be reached");
      }
      return { default: rest };
    });
    const files = filesWith(load);
    renderShell({
      modules: [files],
      rests: createModuleRests([files], async () => restWords),
      messages: start,
    });
    // The home card waits for its module's rest, so the rest's failure is
    // the home screen's.
    expect(
      await screen.findByRole("heading", { name: "This screen ran into a problem" }),
    ).toBeInTheDocument();
    expect(screen.queryByText("Three files changed today")).not.toBeInTheDocument();
    const tried = load.mock.calls.length;
    reachable = true;
    await user.click(screen.getByRole("button", { name: "Try again" }));
    expect(await screen.findByText("Three files changed today")).toBeInTheDocument();
    expect(load.mock.calls.length).toBeGreaterThan(tried);
  });

  it("leaves the rests of modules that are off, but for an off module's own on its screens", async () => {
    const user = userEvent.setup();
    const filesRest = vi.fn(async () => ({ default: rest }));
    const dnsRest = vi.fn(async () => ({
      default: { description: { id: "dns.description" }, icon: Globe } satisfies ModuleRest,
    }));
    const files = filesWith(filesRest);
    const dns: ModuleStart = {
      id: "dns",
      name: { id: "dns.name" },
      routes: [
        {
          path: "/",
          title: { id: "dns.name" },
          screen: async () => ({ default: () => <Words id="dns.screen" /> }),
        },
      ],
      rest: dnsRest,
    };
    const catalogs: Record<string, Messages> = {
      files: restWords,
      dns: { "dns.description": "The server's zones.", "dns.screen": "Every zone there is" },
    };
    const words = vi.fn(async (ids: readonly string[]) =>
      Object.fromEntries(ids.flatMap((id) => Object.entries(catalogs[id] ?? {}))),
    );
    const idle = holdIdle();
    const { router } = renderShell({
      modules: [files, dns],
      rests: createModuleRests([files, dns], words),
      messages: { ...start, "dns.name": "DNS" },
      states: { files: "on", dns: "off" },
    });
    // The rests of the modules that are on load once the first screen has
    // shown, and what waits for every module's, such as the command bar,
    // waits for theirs alone.
    await screen.findByRole("link", { name: "Browse files" });
    await idle.settle();
    await waitFor(() => expect(filesRest).toHaveBeenCalled());
    await user.keyboard("{Control>}k{/Control}");
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByRole("option", { name: /Upload files/ })).toBeInTheDocument();
    expect(dnsRest).not.toHaveBeenCalled();
    expect(words).not.toHaveBeenCalledWith(expect.arrayContaining(["dns"]));
    await user.keyboard("{Escape}");
    // A link to one of the off module's screens loads its rest, which the
    // screen waits for: it says the module is off, with what its rest says
    // the module does, in place of the module's own screen.
    await act(() => router.navigate({ to: "/dns" }));
    // That screen loads on its own the first time, which takes a while
    // when the whole suite runs at once.
    expect(
      await screen.findByRole("heading", { level: 1, name: "DNS is off" }, { timeout: 15_000 }),
    ).toBeInTheDocument();
    expect(screen.getByText("The server's zones.")).toBeInTheDocument();
    expect(screen.queryByText("Every zone there is")).not.toBeInTheDocument();
    expect(dnsRest).toHaveBeenCalledTimes(1);
    expect(words).toHaveBeenLastCalledWith(["dns"]);
  });
});
