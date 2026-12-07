import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { FolderOpen, Upload } from "lucide-react";
import { useIntl } from "react-intl";
import { describe, expect, it, vi } from "vitest";
import { shellMessages } from "@/lib/i18n";
import type { Messages } from "@/lib/messages";
import type { ModuleRest, ModuleStart, ResourceContext } from "@/modules/types";
import { fakeApi, json, renderShell } from "@/test/render";
import { webhook, webhookKind } from "@/test/resources";
import { createModuleRests } from "./module-rests";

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
    // The rail and the home screen show with the module's start alone.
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
});
