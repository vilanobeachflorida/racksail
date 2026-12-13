import { renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { FolderOpen, Globe, RotateCcw, Sparkles } from "lucide-react";
import type { ReactNode } from "react";
import { createIntl, IntlProvider } from "react-intl";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "@/lib/api/client";
import { shellMessages } from "@/lib/i18n";
import type {
  AssistantPanelProps,
  InboxItemView,
  ModuleUI,
  ResourceContext,
} from "@/modules/types";
import { allowConsole } from "@/test/console";
import { fakeApi, json, renderShell } from "@/test/render";
import { webhook, webhookKind } from "@/test/resources";
import { useDetailTabs } from "./contributions";
import {
  assistantHints,
  detailTabs,
  inboxActions,
  ModulesProvider,
  resourceCommands,
  settingsSections,
  startCommands,
  usePermission,
} from "./modules";
import { dockQuery } from "./shell-state";

const realMatchMedia = window.matchMedia;
afterEach(() => {
  window.matchMedia = realMatchMedia;
});

const page = (text: string) => async () => ({ default: () => <p>{text}</p> });

function Deliveries({ kind, resource }: ResourceContext) {
  return <p>{`Deliveries of ${kind} ${resource.id}`}</p>;
}

function Broken(): never {
  throw new Error("the part broke");
}

function Panel({ hints = [] }: AssistantPanelProps) {
  return (
    <ul aria-label="Suggestions">
      {hints.map((h) => (
        <li key={h.key}>{h.key}</li>
      ))}
    </ul>
  );
}

const runInbox = vi.fn();
const runCommand = vi.fn();

// A part whose first load fails, as when a chunk doesn't arrive, and
// whose next one works.
let flakyLoads = 0;
const flaky = async () => {
  flakyLoads += 1;
  if (flakyLoads === 1) {
    throw new Error("the chunk didn't load");
  }
  return { default: () => <p>Loaded on the second try</p> };
};

const files: ModuleUI = {
  id: "files",
  name: { id: "files.name" },
  description: { id: "files.description" },
  icon: FolderOpen,
  tabs: [
    {
      id: "deliveries",
      kinds: ["core.webhook"],
      title: { id: "files.deliveries" },
      tab: async () => ({ default: Deliveries }),
    },
    {
      id: "everywhere",
      kinds: ["*"],
      title: { id: "files.everywhere" },
      tab: page("Everywhere"),
      order: 5,
    },
    {
      id: "sites-only",
      kinds: ["web.site"],
      title: { id: "files.sitesOnly" },
      tab: page("Sites only"),
    },
    {
      id: "secret",
      kinds: ["*"],
      title: { id: "files.secret" },
      tab: page("Secret"),
      permission: "files.secret",
    },
  ],
  resourceCommands: [
    {
      id: "deliveries",
      kinds: ["core.webhook"],
      label: { id: "files.showDeliveries" },
      icon: FolderOpen,
      run: (context) => runCommand(context),
    },
  ],
  settingsSections: [
    {
      id: "web-php",
      page: "web/php",
      title: { id: "files.phpSection" },
      section: page("Upload limits come from Files."),
    },
    {
      id: "general",
      page: "general",
      title: { id: "files.generalSection" },
      section: page("Files in general"),
      order: 2,
    },
    {
      id: "broken",
      page: "general",
      title: { id: "files.broken" },
      section: async () => ({ default: Broken }),
      order: 1,
    },
    {
      id: "flaky",
      page: "notifications",
      title: { id: "files.flaky" },
      section: flaky,
    },
  ],
  overlays: [
    { id: "notice", overlay: page("Shown in front of every screen") },
    { id: "secret", overlay: page("Shown to some"), permission: "files.secret" },
    { id: "broken", overlay: async () => ({ default: Broken }) },
  ],
  inbox: [
    {
      source: "backups",
      codes: ["backup_failed"],
      actions: (item) => [
        {
          id: "again",
          label: { id: "files.runAgain" },
          icon: RotateCcw,
          run: (context) => runInbox(context.item.id, item.code),
        },
      ],
    },
  ],
};

const web: ModuleUI = {
  id: "web",
  name: { id: "web.name" },
  description: { id: "web.description" },
  icon: Globe,
  nav: [{ id: "sites", label: { id: "web.sites" }, icon: Globe, to: "/sites" }],
  routes: [{ path: "/sites", title: { id: "web.sites" }, screen: page("All sites") }],
  settings: [
    {
      id: "php",
      title: { id: "web.php" },
      page: async () => ({ default: () => <h1>PHP defaults</h1> }),
    },
  ],
  assistantHints: [
    { id: "module", description: { id: "web.hint" }, examples: [{ id: "web.hintExample" }] },
    { id: "deploy", kind: "web.site", action: "deploy", description: { id: "web.hint" } },
    { id: "sites", kind: "web.site", description: { id: "web.hint" } },
    { id: "webhooks", kind: "core.webhook", description: { id: "web.hint" } },
  ],
};

const ai: ModuleUI = {
  id: "ai",
  name: { id: "ai.name" },
  description: { id: "ai.description" },
  icon: Sparkles,
  assistant: { panel: async () => ({ default: Panel }) },
  inbox: [
    {
      source: "*",
      codes: ["*"],
      actions: () => [
        { id: "explain", label: { id: "ai.explain" }, values: { what: "this" }, run: () => {} },
      ],
    },
  ],
};

const messages = {
  ...shellMessages,
  "files.name": "Files",
  "files.description": "Files.",
  "files.deliveries": "Deliveries",
  "files.everywhere": "Everywhere",
  "files.sitesOnly": "Sites only",
  "files.secret": "Secret",
  "files.showDeliveries": "Show the deliveries of {name}",
  "files.phpSection": "Uploads",
  "files.generalSection": "Files",
  "files.broken": "Broken",
  "files.flaky": "Flaky",
  "files.runAgain": "Run it again",
  "web.name": "Web hosting",
  "web.description": "Sites.",
  "web.sites": "Sites",
  "web.php": "PHP",
  "web.hint": "Sites and what runs them.",
  "web.hintExample": "Why is my site slow?",
  "ai.name": "Assistant",
  "ai.description": "Answers questions.",
  "ai.explain": "Explain {what}",
};

const intl = createIntl({ locale: "en", messages });

describe("resolving what modules add", () => {
  it("finds tabs for a kind, in order, that the person may see", () => {
    const keys = (kind: string, allowed?: (p?: string) => boolean) =>
      detailTabs([files], kind, intl, allowed).map((t) => t.key);
    expect(keys("core.webhook")).toEqual(["files.deliveries", "files.secret", "files.everywhere"]);
    expect(keys("web.site", (p) => p === undefined)).toEqual([
      "files.sites-only",
      "files.everywhere",
    ]);
  });

  it("finds inbox actions by source and code", () => {
    const backup = { source: "backups", code: "backup_failed" } as InboxItemView;
    expect(inboxActions([files, ai], backup).map((a) => a.key)).toEqual([
      "files.again",
      "ai.explain",
    ]);
    const other = { source: "backups", code: "restore_test_failed" } as InboxItemView;
    expect(inboxActions([files, ai], other).map((a) => a.key)).toEqual(["ai.explain"]);
    const own = { source: "files", code: "backup_failed" } as InboxItemView;
    expect(inboxActions([files], own)).toEqual([]);
  });

  it("finds what modules start, each module's first in turn, up to a count", () => {
    const command = (id: string, start: boolean, permission?: string) => ({
      id,
      label: { id },
      start,
      ...(permission ? { permission } : {}),
      run: () => {},
    });
    const module = (id: ModuleUI["id"], commands: ReturnType<typeof command>[]): ModuleUI => ({
      id,
      name: { id },
      description: { id: `${id}.description` },
      icon: Globe,
      commands,
    });
    const modules = [
      module("network", [command("addresses", false), command("keep", false)]),
      module("web", [command("new-site", true), command("sites", false)]),
      module("mail", [
        command("new-domain", true, "mail.domain.create"),
        command("new-mailbox", true),
        command("new-alias", true),
      ]),
      module("dns", [command("new-zone", true)]),
    ];
    const keys = (count: number, allowed: (p?: string) => boolean = () => true) =>
      startCommands(modules, allowed, count).map((c) => c.key);
    expect(keys(6)).toEqual([
      "web.new-site",
      "mail.new-domain",
      "dns.new-zone",
      "mail.new-mailbox",
      "mail.new-alias",
    ]);
    expect(keys(2)).toEqual(["web.new-site", "mail.new-domain"]);
    expect(keys(6, (p) => p !== "mail.domain.create")).toEqual([
      "web.new-site",
      "mail.new-mailbox",
      "dns.new-zone",
      "mail.new-alias",
    ]);
  });

  it("finds settings sections by page and resource commands by kind", () => {
    expect(settingsSections([files], "general", intl).map((s) => s.key)).toEqual([
      "files.broken",
      "files.general",
    ]);
    expect(settingsSections([files], "web/php", intl).map((s) => s.key)).toEqual(["files.web-php"]);
    expect(settingsSections([files], "updates", intl)).toEqual([]);
    expect(resourceCommands([files], "core.webhook").map((c) => c.key)).toEqual([
      "files.deliveries",
    ]);
    expect(resourceCommands([files], "web.site")).toEqual([]);
  });

  it("finds hints about the kinds and modules on screen, the kind's before its actions'", () => {
    const keys = (scope: Parameters<typeof assistantHints>[1]) =>
      assistantHints([web], scope).map((h) => h.key);
    expect(keys({ kinds: ["web.site"] })).toEqual(["web.sites", "web.deploy"]);
    expect(keys({ modules: ["web"] })).toEqual(["web.module"]);
    expect(keys({ kinds: ["core.webhook"], modules: ["core"] })).toEqual(["web.webhooks"]);
    expect(assistantHints([web], { modules: ["web"] })[0]?.examples).toHaveLength(1);
    expect(keys({})).toEqual([]);
  });
});

function detailPanel() {
  return fakeApi({
    "GET /api/v1/kinds": () => json({ kinds: [webhookKind] }),
    "GET /api/v1/kinds/core.webhook": () => json(webhookKind),
    "GET /api/v1/core/webhooks/whk_01jq0000000000000000000001": () => json(webhook()),
    "GET /api/v1/core/webhooks/whk_01jq0000000000000000000001/history": () =>
      json({ versions: [] }),
    "GET /api/v1/changesets": () => json({ changeSets: [] }),
    "GET /api/v1/events": () => json({ events: [] }),
    "GET /api/v1/jobs": () => json({ jobs: [] }),
    "GET /api/v1/operations": () => json({ operations: [] }),
    "GET /api/v1/health": () => json({ status: "ok", checks: [] }),
  });
}

describe("working out what modules add", () => {
  const can = (permission: string) => permission !== "files.secret";
  const loaded = [files];
  const wrapper = ({ children }: { children: ReactNode }) => (
    <IntlProvider locale="en" messages={messages}>
      <ModulesProvider modules={loaded} can={can}>
        {children}
      </ModulesProvider>
    </IntlProvider>
  );

  it("keeps the permission check and the tabs between renders", () => {
    const { result, rerender } = renderHook(
      () => ({ allowed: usePermission(), tabs: useDetailTabs("core.webhook") }),
      { wrapper },
    );
    const first = result.current;
    rerender();
    expect(result.current.allowed).toBe(first.allowed);
    expect(result.current.tabs).toBe(first.tabs);
    expect(first.tabs.map((t) => t.key)).toEqual(["files.deliveries", "files.everywhere"]);
  });
});

describe("what modules add to other screens", () => {
  // Files puts a part that fails in front of every screen, which React
  // reports as it shows the part's error in its place.
  beforeEach(() => allowConsole(/the part broke/));

  it("shows what modules put in front of every screen, those who may see it", async () => {
    renderShell({
      modules: [files, web],
      messages,
      path: "/web/sites",
      can: (p) => p !== "files.secret",
    });
    expect(await screen.findByText("All sites")).toBeInTheDocument();
    expect(await screen.findByText("Shown in front of every screen")).toBeInTheDocument();
    expect(screen.queryByText("Shown to some")).not.toBeInTheDocument();
    // One that fails shows nothing, rather than an error on every screen.
    expect(screen.queryByText(/broke/)).not.toBeInTheDocument();
  });

  it("adds tabs to a kind's detail screen, which load when opened", async () => {
    const user = userEvent.setup();
    renderShell({
      modules: [files],
      messages,
      api: detailPanel(),
      path: "/core/webhooks/whk_01jq0000000000000000000001",
      can: (p) => p !== "files.secret",
    });
    const tab = await screen.findByRole("tab", { name: "Deliveries" });
    expect(screen.getByRole("tab", { name: "Everywhere" })).toBeInTheDocument();
    expect(screen.queryByRole("tab", { name: "Sites only" })).not.toBeInTheDocument();
    expect(screen.queryByRole("tab", { name: "Secret" })).not.toBeInTheDocument();
    await user.click(tab);
    expect(
      await screen.findByText("Deliveries of core.webhook whk_01jq0000000000000000000001"),
    ).toBeInTheDocument();
  });

  it("offers commands for the resource on screen in the command bar", async () => {
    const user = userEvent.setup();
    runCommand.mockClear();
    renderShell({
      modules: [files],
      messages,
      api: detailPanel(),
      path: "/core/webhooks/whk_01jq0000000000000000000001",
    });
    await screen.findByRole("tab", { name: "Deliveries" });
    await user.keyboard("{Control>}k{/Control}");
    const bar = await screen.findByRole("dialog", { name: "Command bar" });
    const command = await within(bar).findByRole("option", {
      name: "Show the deliveries of https://hooks.example.com/racksail",
    });
    await user.click(command);
    expect(runCommand).toHaveBeenCalledOnce();
    expect(runCommand.mock.calls[0]?.[0]).toMatchObject({
      kind: "core.webhook",
      resource: { id: "whk_01jq0000000000000000000001" },
    });
  });

  it("says why a command for the resource on screen failed, once the bar is closed", async () => {
    const user = userEvent.setup();
    runCommand.mockClear();
    const why = "Adminer isn't ready yet. Set it up, or wait for it to finish starting.";
    runCommand.mockRejectedValueOnce(
      new ApiError(409, {
        type: "about:blank",
        code: "databases.adminer_not_ready",
        status: 409,
        title: "Conflict",
        detail: why,
      }),
    );
    renderShell({
      modules: [files],
      messages,
      api: detailPanel(),
      path: "/core/webhooks/whk_01jq0000000000000000000001",
    });
    await screen.findByRole("tab", { name: "Deliveries" });
    await user.keyboard("{Control>}k{/Control}");
    const bar = await screen.findByRole("dialog", { name: "Command bar" });
    await user.click(
      await within(bar).findByRole("option", {
        name: "Show the deliveries of https://hooks.example.com/racksail",
      }),
    );
    expect(await screen.findByText(why)).toBeInTheDocument();
    expect(screen.queryByRole("dialog", { name: "Command bar" })).not.toBeInTheDocument();
  });

  it("adds sections to settings pages, each failing on its own", async () => {
    const { router } = renderShell({ modules: [web, files], messages, path: "/settings/web/php" });
    expect(await screen.findByRole("heading", { name: "PHP defaults" })).toBeInTheDocument();
    expect(await screen.findByText("Upload limits come from Files.")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Uploads" })).toBeInTheDocument();

    const quiet = vi.spyOn(console, "error").mockImplementation(() => {});
    await router.navigate({ to: "/settings/general" });
    expect(await screen.findByText("Files in general")).toBeInTheDocument();
    expect(await screen.findByText("What Files adds here ran into a problem")).toBeInTheDocument();
    expect(screen.getByText("the part broke")).toBeInTheDocument();
    expect(screen.getByRole("heading", { level: 1, name: "General" })).toBeInTheDocument();
    quiet.mockRestore();
  });

  it("loads a part again when its load failed and Try again is pressed", async () => {
    const user = userEvent.setup();
    const quiet = vi.spyOn(console, "error").mockImplementation(() => {});
    renderShell({ modules: [web, files], messages, path: "/settings/notifications" });
    const failed = (await screen.findByText("the chunk didn't load")).closest(
      "[data-slot=error-state]",
    ) as HTMLElement;
    await user.click(within(failed).getByRole("button", { name: "Try again" }));
    expect(await screen.findByText("Loaded on the second try")).toBeInTheDocument();
    expect(flakyLoads).toBe(2);
    quiet.mockRestore();
  });

  it("adds actions to inbox items", async () => {
    const user = userEvent.setup();
    runInbox.mockClear();
    const item = {
      id: "backups:failed",
      category: "job",
      severity: "error",
      source: "backups",
      code: "backup_failed",
      title: "Last night's backup failed",
      time: new Date().toISOString(),
      scope: { level: "server" },
      version: "1",
      actions: [],
    };
    const api = fakeApi({
      "GET /api/v1/inbox": () => json({ items: [item], dismissed: 0 }),
      "GET /api/v1/kinds": () => json({ kinds: [] }),
      "GET /api/v1/health": () => json({ status: "ok", checks: [] }),
      "GET /api/v1/jobs": () => json({ jobs: [] }),
      "GET /api/v1/events": () => json({ events: [] }),
    });
    renderShell({ modules: [files, ai], messages, api });
    const card = await screen.findByRole("region", { name: /Needs your attention/ });
    const again = await within(card).findByRole("button", { name: "Run it again" });
    expect(within(card).getByRole("button", { name: "Explain this" })).toBeInTheDocument();
    await user.click(again);
    expect(runInbox).toHaveBeenCalledWith("backups:failed", "backup_failed");
  });

  it("hands the assistant the hints of what is on screen", async () => {
    window.matchMedia = (query: string) =>
      ({
        ...realMatchMedia(query),
        matches: [dockQuery, "(min-width: 48rem)"].includes(query),
      }) as MediaQueryList;
    const { router } = renderShell({ modules: [web, ai], messages, path: "/web/sites" });
    const suggestions = await screen.findByRole("list", { name: "Suggestions" });
    await waitFor(() => expect(within(suggestions).getByText("web.module")).toBeInTheDocument());
    await router.navigate({ to: "/" });
    await waitFor(() =>
      expect(within(suggestions).queryByText("web.module")).not.toBeInTheDocument(),
    );
  });
});
