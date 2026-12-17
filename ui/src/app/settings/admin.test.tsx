import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Blocks } from "lucide-react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { shellMessages } from "@/lib/i18n";
import type { ModuleId } from "@/modules/registry";
import type { ModuleEntry } from "@/modules/types";
import { axeTimeout, axeViolations } from "@/test/axe";
import { fakeApi, fakeLive, json, renderShell } from "@/test/render";

afterEach(() => {
  vi.restoreAllMocks();
});

const shell = {
  "GET /api/v1/jobs": () => json({ jobs: [] }),
  "GET /api/v1/events": () => json({ events: [] }),
};

const preview = (title: string, extra: Record<string, unknown> = {}) => ({
  id: "chg_preview",
  title,
  state: "planned",
  risk: "medium",
  dryRun: true,
  createdAt: "2026-10-15T12:00:00Z",
  estimate: { downloadBytes: 4_000_000, diskBytes: 12_000_000, memoryBytes: 40 * 1024 * 1024 },
  changes: [],
  effects: [
    { type: "package", action: "install", target: "webd", downloadBytes: 4_000_000 },
    { type: "port", action: "open", target: "443/tcp" },
  ],
  ...extra,
});

const manifest = (id: string, extra: Record<string, unknown> = {}) => ({
  id,
  name: id === "net" ? "Network" : "Notes",
  description: `The ${id} module.`,
  version: "0.1.0",
  license: "AGPL-3.0-or-later",
  category: "operations",
  dependencies: {},
  profiles: ["all-in-one"],
  hardware: {},
  cost: { idleMemoryMB: 4, activeMemoryMB: 40, diskMB: 10 },
  upstream: [],
  ...extra,
});

describe("the modules page", () => {
  it("lists modules and previews turning one on before applying it", {
    timeout: axeTimeout(1),
  }, async () => {
    const user = userEvent.setup();
    const calls: string[] = [];
    const api = fakeApi({
      ...shell,
      "GET /api/v1/modules": () =>
        json({
          modules: [
            {
              manifest: manifest("net", { required: true }),
              enabled: true,
              state: "on",
              usage: { resources: 3 },
              resource: "mod_net",
            },
            {
              manifest: manifest("notes"),
              enabled: false,
              state: "off",
              usage: { resources: 0 },
              resource: "mod_notes",
              needs: ["net"],
            },
          ],
        }),
      "GET /api/v1/modules/profiles": () =>
        json({
          profiles: [
            {
              id: "all-in-one",
              name: "All-in-one",
              description: "Everything.",
              modules: ["net", "notes"],
            },
          ],
        }),
      "POST /api/v1/modules/notes/actions/turn_on": (request) => {
        calls.push(`turn_on ${new URL(request.url).search}`);
        return json(preview("Turn on Notes"));
      },
      "POST /api/v1/changesets/chg_preview/apply": () => {
        calls.push("apply");
        return json({ ...preview("Turn on Notes"), dryRun: false, state: "applying" }, 202);
      },
    });
    const { container } = renderShell({
      modules: [],
      messages: shellMessages,
      api,
      path: "/settings/modules",
    });
    expect(await screen.findByRole("heading", { level: 1, name: "Modules" })).toBeInTheDocument();
    const notes = await screen.findByRole("group", { name: "Notes" });
    expect(within(notes).getByText("Off")).toBeInTheDocument();
    expect(within(notes).getByText("Needs net, which turn on with it.")).toBeInTheDocument();
    const net = screen.getByRole("group", { name: "Network" });
    expect(within(net).getByText("Always on")).toBeInTheDocument();
    expect(within(net).getByRole("button", { name: "Turn off" })).toBeDisabled();

    await user.click(within(notes).getByRole("button", { name: "Turn on" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText("Turn on Notes")).toBeInTheDocument();
    expect(calls).toEqual(["turn_on ?dryRun=true"]);
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(calls).toEqual(["turn_on ?dryRun=true", "apply"]));
    expect(await axeViolations(container)).toEqual([]);
  });

  it("names modules and profiles in the person's language", async () => {
    const user = userEvent.setup();
    const api = fakeApi({
      ...shell,
      "GET /api/v1/modules": () =>
        json({
          modules: [
            {
              manifest: manifest("notes"),
              enabled: false,
              state: "off",
              usage: { resources: 0 },
              resource: "mod_notes",
              needs: ["net"],
            },
          ],
        }),
      "GET /api/v1/modules/profiles": () =>
        json({
          profiles: [
            { id: "home-server", name: "home server", description: "At home.", modules: ["notes"] },
          ],
        }),
    });
    // The registry doesn't know the fictional module this file's panel has.
    // It's off, so the page describes it by its rest's words without
    // loading the rest.
    const rest = vi.fn(async () => ({
      default: { description: { id: "notes.description" }, icon: Blocks },
    }));
    const notes: ModuleEntry = { id: "notes" as ModuleId, name: { id: "notes.name" }, rest };
    renderShell({
      modules: [notes],
      states: { ["notes" as ModuleId]: "off" },
      messages: {
        ...shellMessages,
        "notes.name": "Notizen",
        "notes.description": "Notizen für alle.",
      },
      api,
      path: "/settings/modules",
    });
    const card = await screen.findByRole("group", { name: "Notizen" });
    expect(within(card).getByText("Notizen für alle.")).toBeInTheDocument();
    expect(rest).not.toHaveBeenCalled();
    // A module the panel has no screens for keeps its id.
    expect(within(card).getByText("Needs net, which turn on with it.")).toBeInTheDocument();
    await user.click(screen.getByRole("combobox", { name: "Profile" }));
    await user.click(await screen.findByRole("option", { name: "Home server" }));
    expect(
      await screen.findByText(
        "Storage, shares, apps and virtual machines for a home or small office.",
      ),
    ).toBeInTheDocument();
  });

  it("asks for the module's name, and offers its resources, before removing it", async () => {
    const user = userEvent.setup();
    let sent: Record<string, unknown> | undefined;
    let exported = 0;
    const save = vi.fn();
    vi.spyOn(URL, "createObjectURL").mockImplementation(() => {
      save();
      return "blob:export";
    });
    vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
    const api = fakeApi({
      ...shell,
      "GET /api/v1/modules": () =>
        json({
          modules: [
            {
              manifest: manifest("notes", {
                upstream: [
                  {
                    id: "notesd",
                    name: "Notesd",
                    license: "MIT",
                    source: { type: "debian", packages: ["notesd"] },
                    install: "With the first note.",
                  },
                  // Never installed on this amd64 server, so not listed.
                  {
                    id: "notesd-arm",
                    name: "Notesd for Arm",
                    license: "MIT",
                    source: { type: "debian", packages: ["notesd-arm"] },
                    install: "With the first note.",
                    arch: ["arm64"],
                  },
                ],
              }),
              enabled: false,
              state: "off",
              usage: { resources: 2 },
              installed: ["notesd"],
              resource: "mod_notes",
              exportable: true,
              arch: "amd64",
            },
          ],
        }),
      "GET /api/v1/modules/profiles": () => json({ profiles: [] }),
      "GET /api/v1/modules/notes/software": () =>
        json({
          software: [
            {
              id: "notesd",
              name: "Notesd",
              license: "MIT",
              source: { type: "debian", packages: ["notesd"] },
              install: "With the first note.",
              installed: true,
              downloadBytes: 3_000_000,
              diskBytes: 9_000_000,
              packages: [{ name: "notesd", version: "1.2-1" }],
            },
          ],
        }),
      "GET /api/v1/modules/notes/export": () => {
        exported++;
        return json({
          module: "notes",
          version: "0.1.0",
          exported: "2026-10-16T08:00:00Z",
          resources: [],
        });
      },
      "POST /api/v1/modules/notes/actions/remove": async (request) => {
        sent = (await request.json()) as Record<string, unknown>;
        return json(preview("Remove Notes", { risk: "high" }));
      },
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/modules" });
    const notes = await screen.findByRole("group", { name: "Notes" });

    // What it installs, as the server says.
    await user.click(
      within(notes).getByRole("button", { name: "Installs once something needs it: Notesd" }),
    );
    expect(await within(notes).findByText("notesd 1.2-1")).toBeInTheDocument();
    expect(within(notes).getByText("Installed")).toBeInTheDocument();

    await user.click(within(notes).getByRole("button", { name: "Remove" }));
    const dialog = await screen.findByRole("alertdialog");
    const confirm = within(dialog).getByRole("button", { name: "Preview removing it" });
    expect(confirm).toBeDisabled();
    // Without its data, its resources are offered first.
    expect(within(dialog).queryByRole("button", { name: "Download its resources" })).toBeNull();
    await user.click(within(dialog).getByRole("checkbox", { name: "Keep its data" }));
    await user.click(within(dialog).getByRole("button", { name: "Download its resources" }));
    await waitFor(() => expect(save).toHaveBeenCalled());
    expect(exported).toBe(1);
    // The name has to be typed as it is.
    const typed = within(dialog).getByRole("textbox");
    await user.type(typed, "notes");
    expect(confirm).toBeDisabled();
    await user.clear(typed);
    await user.type(typed, "Notes");
    await user.click(confirm);
    expect(await screen.findByText("Remove Notes")).toBeInTheDocument();
    expect(sent).toEqual({ confirm: "Notes", keepData: false });
  });

  it("removes a module that can't keep its resources while it is off, with them", async () => {
    const user = userEvent.setup();
    let sent: Record<string, unknown> | undefined;
    const api = fakeApi({
      ...shell,
      "GET /api/v1/modules": () =>
        json({
          modules: [
            {
              manifest: manifest("notes"),
              enabled: true,
              state: "active",
              usage: { resources: 2 },
              resource: "mod_notes",
              exportable: true,
            },
          ],
        }),
      "GET /api/v1/modules/profiles": () => json({ profiles: [] }),
      "POST /api/v1/modules/notes/actions/remove": async (request) => {
        sent = (await request.json()) as Record<string, unknown>;
        return json(preview("Remove Notes", { risk: "high" }));
      },
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/modules" });
    // Its category's heading is translated, not its id.
    expect(
      await screen.findByRole("heading", { level: 2, name: "Operations" }),
    ).toBeInTheDocument();
    const notes = screen.getByRole("group", { name: "Notes" });
    const off = within(notes).getByRole("button", { name: "Turn off" });
    expect(off).toBeDisabled();
    expect(off).toHaveAccessibleDescription(
      "Notes can't keep its 2 resources while it is off. Delete them first, or remove it with its data.",
    );

    await user.click(within(notes).getByRole("button", { name: "Remove" }));
    const dialog = await screen.findByRole("alertdialog");
    const keep = within(dialog).getByRole("checkbox", { name: "Keep its data" });
    expect(keep).toBeDisabled();
    expect(keep).not.toBeChecked();
    expect(keep).toHaveAccessibleDescription(
      "Notes can't keep its 2 resources while it is off, so removing it deletes them.",
    );
    expect(
      within(dialog).getByRole("button", { name: "Download its resources" }),
    ).toBeInTheDocument();
    await user.type(within(dialog).getByRole("textbox"), "Notes");
    await user.click(within(dialog).getByRole("button", { name: "Preview removing it" }));
    expect(await screen.findByText("Remove Notes")).toBeInTheDocument();
    expect(sent).toEqual({ confirm: "Notes", keepData: false });
  });

  it("follows modules as their states change", async () => {
    const { live, sources } = fakeLive();
    let state = "on";
    const api = fakeApi({
      ...shell,
      "GET /api/v1/modules": () =>
        json({
          modules: [
            {
              manifest: manifest("notes"),
              enabled: true,
              state,
              usage: { resources: state === "active" ? 1 : 0 },
              resource: "mod_notes",
            },
          ],
        }),
      "GET /api/v1/modules/profiles": () => json({ profiles: [] }),
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/modules", live });
    const notes = await screen.findByRole("group", { name: "Notes" });
    expect(within(notes).getByText("On")).toBeInTheDocument();
    const stream = await waitFor(() => {
      const found = sources.find((s) => s.url.startsWith("/api/v1/resources/stream"));
      expect(found).toBeDefined();
      return found;
    });
    // Notices of every kind come over one connection, and the page hears
    // those of modules.
    expect(stream?.url).toBe("/api/v1/resources/stream");
    state = "active";
    stream?.emit("notice", { op: "status", id: "mod_notes", kind: "core.module", phase: "ready" });
    expect(await within(notes).findByText("Active")).toBeInTheDocument();
  });

  it("says why a module's last change hasn't finished", async () => {
    const waiting =
      "Notes can't finish changing until the panel reaches web2. The agent isn't reachable: dial tcp 10.0.0.12:7443: i/o timeout. It tries again until then, or until the server is removed from the cluster.";
    const api = fakeApi({
      ...shell,
      "GET /api/v1/modules": () =>
        json({
          modules: [
            {
              manifest: manifest("notes"),
              enabled: false,
              state: "active",
              usage: { resources: 1 },
              resource: "mod_notes",
              unfinished: waiting,
            },
          ],
        }),
      "GET /api/v1/modules/profiles": () => json({ profiles: [] }),
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/modules" });
    const notes = await screen.findByRole("group", { name: "Notes" });
    expect(within(notes).getByText("Its last change hasn't finished")).toBeInTheDocument();
    expect(within(notes).getByText(waiting)).toBeInTheDocument();
  });
});

describe("the rules page", () => {
  it("tries a rule on a change and shows what it decides", async () => {
    const user = userEvent.setup();
    let sent: Record<string, unknown> | undefined;
    const api = fakeApi({
      ...shell,
      "GET /api/v1/core/policies": () =>
        json({
          items: [
            {
              id: "pol_1",
              kind: "core.policy",
              revision: 1,
              generation: 1,
              scope: { level: "server" },
              createdAt: "2026-10-15T12:00:00Z",
              updatedAt: "2026-10-15T12:00:00Z",
              spec: {
                name: "No test domains",
                type: "validate",
                kinds: ["web.site"],
                enabled: true,
              },
            },
          ],
        }),
      "POST /api/v1/rules/test": async (request) => {
        sent = (await request.json()) as Record<string, unknown>;
        return json({
          applies: true,
          refused: true,
          message: "Test domains aren't allowed.",
          cost: 12,
          costLimit: 100000,
          points: ["web.site.create.validate"],
        });
      },
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/rules" });
    expect(await screen.findByRole("heading", { level: 1, name: "Rules" })).toBeInTheDocument();
    expect(await screen.findByText("No test domains")).toBeInTheDocument();
    expect(screen.getByRole("table", { name: "Server rules" })).toBeInTheDocument();
    await user.type(screen.getByRole("textbox", { name: "Name" }), "Try");
    await user.type(screen.getByRole("textbox", { name: "Kind" }), "web.site");
    await user.type(
      screen.getByRole("textbox", { name: "Expression" }),
      'resource.spec.domain.endsWith(".test")',
    );
    await user.click(screen.getByRole("button", { name: "Try it" }));
    expect(await screen.findByText("The rule refuses the change")).toBeInTheDocument();
    expect(screen.getByText("It cost 12 of the 100,000 an evaluation may.")).toBeInTheDocument();
    expect(sent?.kind).toBe("web.site");
    expect((sent?.rule as Record<string, unknown> | undefined)?.type).toBe("validate");

    // Settings that aren't JSON are caught before anything is sent.
    sent = undefined;
    const spec = screen.getByRole("textbox", { name: "Settings after the change, as JSON" });
    await user.clear(spec);
    await user.type(spec, "not json");
    await user.click(screen.getByRole("button", { name: "Try it" }));
    expect(await screen.findByText("The settings aren't valid JSON.")).toBeInTheDocument();
    expect(sent).toBeUndefined();
  });

  it("lists hooks and points, switches a hook back on and turns safe mode on and off", {
    timeout: axeTimeout(1),
  }, async () => {
    const user = userEvent.setup();
    let breakerOff = true;
    let enabled: unknown;
    let safe: Record<string, unknown> = { active: false };
    let entriesAsked = 0;
    const guard = () => ({
      owner: "addon:site-guard",
      label: "Site guard 1.2.0",
      kind: "validate",
      point: "web.site.deploy.validate",
      priority: 100,
      failures: breakerOff ? 5 : 0,
      disabled: breakerOff,
    });
    const caddy = {
      owner: "module:web",
      kind: "system",
      point: "system.caddy.config",
      priority: 0,
    };
    const api = fakeApi({
      ...shell,
      "GET /api/v1/core/policies": () => json({ items: [] }),
      "GET /api/v1/hooks": () => json({ hooks: [caddy, guard()] }),
      "POST /api/v1/hooks/enable": async (request) => {
        enabled = await request.json();
        breakerOff = false;
        return new Response(null, { status: 204 });
      },
      "GET /api/v1/hooks/points": (request) => {
        const prefix = new URL(request.url).searchParams.get("prefix") ?? "";
        const points = [
          {
            point: "system.caddy.config",
            description: "Caddy's configuration",
            config: true,
            checked: true,
            invariants: ["admin.listen"],
            hooks: [caddy],
          },
          {
            point: "web.site.deploy.validate",
            kind: "web.site",
            operation: "deploy",
            stage: "validate",
            hooks: [guard()],
          },
          { point: "web.site.delete.validate", kind: "web.site", operation: "delete" },
        ];
        return json({ points: points.filter((p) => p.point.startsWith(prefix)) });
      },
      "GET /api/v1/safe-mode": () => json(safe),
      "POST /api/v1/safe-mode": async (request) => {
        const { reason } = (await request.json()) as { reason: string };
        safe = {
          active: true,
          sources: [{ kind: "console", reason, since: "2026-10-15T12:00:00Z" }],
        };
        return json(safe);
      },
      "DELETE /api/v1/safe-mode": () => {
        safe = { active: false };
        return json(safe);
      },
      "GET /api/v1/addons/entries": () => {
        entriesAsked++;
        return json({ entries: [] });
      },
    });
    const { container } = renderShell({
      modules: [],
      messages: shellMessages,
      api,
      path: "/settings/rules",
    });

    const hooks = await screen.findByRole("region", { name: "Hooks" });
    expect(await within(hooks).findByText("Site guard 1.2.0")).toBeInTheDocument();
    expect(within(hooks).getByRole("table", { name: "Hooks" })).toBeInTheDocument();
    expect(within(hooks).getByText("Patches configuration")).toBeInTheDocument();
    expect(within(hooks).getByText("Switched off")).toBeInTheDocument();
    await user.click(
      within(hooks).getByRole("button", {
        name: "Switch Site guard 1.2.0 back on at web.site.deploy.validate",
      }),
    );
    await waitFor(() => expect(within(hooks).queryByText("Switched off")).not.toBeInTheDocument());
    expect(enabled).toEqual({ owner: "addon:site-guard", point: "web.site.deploy.validate" });

    const points = await screen.findByRole("region", { name: "Hook points" });
    expect(await within(points).findByText("system.caddy.config")).toBeInTheDocument();
    expect(
      within(points).getByText("Configuration, checked before it is kept"),
    ).toBeInTheDocument();
    expect(
      within(points).getByText("Hooks can only make these stricter: admin.listen"),
    ).toBeInTheDocument();
    expect(within(points).getByText("Nothing attached")).toBeInTheDocument();
    await user.type(
      within(points).getByRole("textbox", { name: "Points starting with" }),
      "web.site.de",
    );
    await waitFor(() =>
      expect(within(points).queryByText("system.caddy.config")).not.toBeInTheDocument(),
    );
    expect(within(points).getByText("web.site.deploy.validate")).toBeInTheDocument();
    expect(within(points).getByText("web.site.delete.validate")).toBeInTheDocument();

    const safeMode = screen.getByRole("region", { name: "Safe mode" });
    expect(within(safeMode).getByText("Safe mode is off, and add-ons run.")).toBeInTheDocument();
    const turnOn = within(safeMode).getByRole("button", { name: "Turn on safe mode" });
    expect(turnOn).toBeDisabled();
    await user.type(
      within(safeMode).getByRole("textbox", { name: "Why" }),
      "An add-on keeps failing",
    );
    await waitFor(() => expect(entriesAsked).toBeGreaterThan(0));
    const askedBefore = entriesAsked;
    await user.click(turnOn);
    expect(
      await within(safeMode).findByText("Safe mode is on, so no add-on runs"),
    ).toBeInTheDocument();
    // What add-ons add to the panel goes with them.
    await waitFor(() => expect(entriesAsked).toBeGreaterThan(askedBefore));
    expect(
      within(safeMode).getByText(
        "Turned on from the console or this panel: An add-on keeps failing",
        { exact: false },
      ),
    ).toBeInTheDocument();
    expect(await axeViolations(container)).toEqual([]);
    await user.click(within(safeMode).getByRole("button", { name: "Turn off safe mode" }));
    expect(
      await within(safeMode).findByText("Safe mode is off, and add-ons run."),
    ).toBeInTheDocument();
  });

  it("keeps and tries the rules of a reseller or an account", async () => {
    const user = userEvent.setup();
    let listed = "";
    let sent: Record<string, unknown> | undefined;
    let created: Record<string, unknown> | undefined;
    const api = fakeApi({
      ...shell,
      "GET /api/v1/core/policies": () => json({ items: [] }),
      "GET /api/v1/core/account-policies": (request) => {
        listed = new URL(request.url).searchParams.get("scope") ?? "";
        return json({
          items: [
            {
              id: "apol_1",
              kind: "core.account_policy",
              revision: 1,
              generation: 1,
              scope: { level: "account", id: "acct_1" },
              createdAt: "2026-10-15T12:00:00Z",
              updatedAt: "2026-10-15T12:00:00Z",
              spec: { name: "Small mailboxes", type: "default", enabled: true },
            },
          ],
        });
      },
      "POST /api/v1/rules/test": async (request) => {
        sent = (await request.json()) as Record<string, unknown>;
        return json({ applies: false, cost: 0, costLimit: 100000 });
      },
      "POST /api/v1/core/account-policies": async (request) => {
        created = (await request.json()) as Record<string, unknown>;
        return json(preview("Create account rule"));
      },
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/rules" });
    await screen.findByRole("heading", { level: 2, name: "Server rules" });
    const [owner] = screen.getAllByRole("combobox", { name: "Rules of" });
    if (!owner) {
      throw new Error("no owner field");
    }
    await user.click(owner);
    await user.click(await screen.findByRole("option", { name: "An account" }));
    expect(screen.getByText("Give the account's ID to see its rules.")).toBeInTheDocument();
    await user.type(screen.getByRole("textbox", { name: "The account's ID" }), "acct_1");
    expect(await screen.findByText("Small mailboxes")).toBeInTheDocument();
    expect(listed).toBe("account:acct_1");
    expect(
      screen.getByRole("heading", { level: 2, name: "The account's rules" }),
    ).toBeInTheDocument();

    await user.type(screen.getByRole("textbox", { name: "Name" }), "Quota");
    await user.type(screen.getByRole("textbox", { name: "Kind" }), "mail.mailbox");
    await user.click(screen.getByRole("button", { name: "Try it" }));
    expect(await screen.findByText("The rule doesn't apply to this change.")).toBeInTheDocument();
    expect(sent?.owner).toEqual({ level: "account", id: "acct_1" });
    expect(sent?.scope).toEqual({ level: "account", id: "acct_1" });
    await user.click(screen.getByRole("button", { name: "Save as the account's rule" }));
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    expect(created?.scope).toEqual({ level: "account", id: "acct_1" });
  });

  it("marks the hooks that hold core.override", async () => {
    const api = fakeApi({
      ...shell,
      "GET /api/v1/core/policies": () => json({ items: [] }),
      "GET /api/v1/hooks": () =>
        json({
          hooks: [
            {
              owner: "addon:cdn",
              label: "CDN 2.0.0",
              kind: "system",
              point: "system.caddy.config",
              priority: 0,
              override: true,
            },
            { owner: "module:web", kind: "system", point: "system.caddy.config", priority: 0 },
          ],
        }),
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/rules" });
    const hooks = await screen.findByRole("region", { name: "Hooks" });
    expect(await within(hooks).findByText("CDN 2.0.0")).toBeInTheDocument();
    expect(within(hooks).getAllByText("Holds core.override")).toHaveLength(1);
  });

  it("lists each of the hooks a part adds alike at one point", async () => {
    const errors = vi.spyOn(console, "error");
    // An importer for each source is a hook of the same kind at the same point.
    const importer = {
      owner: "module:migration",
      kind: "validate",
      point: "core.account.create.validate",
      priority: 10,
    };
    const api = fakeApi({
      ...shell,
      "GET /api/v1/core/policies": () => json({ items: [] }),
      "GET /api/v1/hooks": () =>
        json({ hooks: [importer, importer, { ...importer, priority: 20 }] }),
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/rules" });
    const hooks = await screen.findByRole("region", { name: "Hooks" });
    const table = await within(hooks).findByRole("table", { name: "Hooks" });
    expect(within(table).getAllByText("module:migration")).toHaveLength(3);
    expect(errors.mock.calls.flat().join(" ")).not.toMatch(/same key/);
    errors.mockRestore();
  });

  it("says safe mode from the boot option lasts until the server starts without it", async () => {
    const api = fakeApi({
      ...shell,
      "GET /api/v1/core/policies": () => json({ items: [] }),
      "GET /api/v1/safe-mode": () =>
        json({
          active: true,
          sources: [{ kind: "boot", reason: "The server was started with the boot option." }],
        }),
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/rules" });
    const safeMode = await screen.findByRole("region", { name: "Safe mode" });
    expect(
      within(safeMode).getByText("The server was started with the racksail.safe_mode boot option."),
    ).toBeInTheDocument();
    expect(
      within(safeMode).getByText(
        "The boot option keeps safe mode on until the server starts without it.",
      ),
    ).toBeInTheDocument();
    expect(within(safeMode).queryByRole("button", { name: "Turn off safe mode" })).toBeNull();
    // Without core.hook.read the hooks and their points stay out of sight.
    expect(screen.queryByRole("region", { name: "Hooks" })).toBeNull();
    expect(screen.queryByRole("region", { name: "Hook points" })).toBeNull();
  });
});

describe("the notifications page", () => {
  it("saves your preferences and lists the server's channels", async () => {
    const user = userEvent.setup();
    let saved: Record<string, unknown> | undefined;
    const puts: string[] = [];
    const api = fakeApi({
      ...shell,
      "GET /api/v1/notifications/preferences": () => json({ email: false }),
      "PUT /api/v1/notifications/preferences": async (request) => {
        const dryRun = new URL(request.url).searchParams.get("dryRun") === "true";
        puts.push(dryRun ? "preview" : "apply");
        saved = (await request.json()) as Record<string, unknown>;
        return dryRun
          ? json(preview("Change notification preferences", { risk: "low" }))
          : json({ ...preview("Change notification preferences"), dryRun: false }, 202);
      },
      "GET /api/v1/core/notification-channels": () =>
        json({
          items: [
            {
              id: "nch_1",
              kind: "core.notification_channel",
              revision: 1,
              generation: 1,
              scope: { level: "server" },
              createdAt: "2026-10-15T12:00:00Z",
              updatedAt: "2026-10-15T12:00:00Z",
              spec: { name: "Ops on ntfy", type: "ntfy", events: ["*.failed"] },
              status: { lastError: "the server answered 401 Unauthorized" },
            },
          ],
        }),
      "GET /api/v1/core/mail-relays": () => json({ items: [] }),
      "GET /api/v1/notifications": () => json({ notifications: [] }),
      "GET /api/v1/notifications/types": () => json({ types: [] }),
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/notifications" });
    expect(
      await screen.findByRole("heading", { level: 1, name: "Notifications" }),
    ).toBeInTheDocument();
    expect(await screen.findByText("Ops on ntfy")).toBeInTheDocument();
    expect(screen.getByText("the server answered 401 Unauthorized")).toBeInTheDocument();
    expect(screen.getByRole("table", { name: "Channels" })).toBeInTheDocument();

    await user.click(screen.getByRole("switch", { name: "Email me" }));
    const [events] = screen.getAllByRole("textbox", { name: "Events" });
    if (!events) {
      throw new Error("no events field");
    }
    await user.type(events, "*.failed, security.*");
    await user.click(screen.getByRole("switch", { name: "Quiet hours" }));
    const mine = screen.getByRole("region", { name: "Your notifications" });
    await user.click(within(mine).getByRole("button", { name: "Preview the change" }));
    // Like every change, it is previewed first, then sent again to apply.
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText("Change notification preferences")).toBeInTheDocument();
    expect(saved?.email).toBe(true);
    expect(saved?.events).toEqual(["*.failed", "security.*"]);
    expect(saved?.quietHours).toMatchObject({ start: "22:00", end: "07:00" });
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(puts).toEqual(["preview", "apply"]));
  });

  it("names the channel types built in and their settings from the catalogs", async () => {
    const user = userEvent.setup();
    // The panel's English differs from the catalogs', which the screen shows
    // for the types built into the panel, and only for those.
    const api = fakeApi({
      ...shell,
      "GET /api/v1/notifications/preferences": () => json({ email: false }),
      "GET /api/v1/core/notification-channels": () =>
        json({
          items: [
            {
              id: "nch_1",
              kind: "core.notification_channel",
              revision: 1,
              generation: 1,
              scope: { level: "server" },
              createdAt: "2026-10-15T12:00:00Z",
              updatedAt: "2026-10-15T12:00:00Z",
              spec: { name: "Ops", type: "webhook", events: ["*.failed"] },
            },
          ],
        }),
      "GET /api/v1/core/mail-relays": () => json({ items: [] }),
      "GET /api/v1/notifications": () => json({ notifications: [] }),
      "GET /api/v1/notifications/types": () =>
        json({
          types: [
            {
              name: "webhook",
              title: "The panel's webhook",
              description: "The panel's description.",
              secrets: ["secret"],
              schema: {
                type: "object",
                required: ["url"],
                properties: {
                  url: {
                    type: "string",
                    description: "The panel's help",
                    examples: ["https://panel.example"],
                  },
                  secret: { type: "string", description: "The panel's help for the secret" },
                },
              },
            },
            {
              name: "gotify",
              title: "Gotify",
              description: "Pushes to a Gotify server.",
              provider: "gotify-addon",
              schema: {
                type: "object",
                properties: { token: { type: "string", description: "The application's token" } },
              },
            },
          ],
        }),
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/notifications" });
    const channels = await screen.findByRole("table", { name: "Channels" });
    await waitFor(() =>
      expect(within(channels).getByRole("cell", { name: "Webhook" })).toBeInTheDocument(),
    );

    await user.click(screen.getByRole("button", { name: "Add a channel" }));
    await user.click(screen.getByRole("combobox", { name: "Type" }));
    expect(await screen.findByRole("option", { name: "Webhook" })).toBeInTheDocument();
    await user.click(screen.getByRole("option", { name: "Gotify" }));
    // An add-on's type brings no catalogs, so it reads as the panel says.
    expect(await screen.findByText("Pushes to a Gotify server.")).toBeInTheDocument();
    expect(screen.getByText("The application's token")).toBeInTheDocument();

    await user.click(screen.getByRole("combobox", { name: "Type" }));
    await user.click(await screen.findByRole("option", { name: "Webhook" }));
    expect(
      await screen.findByText(
        "Posts each notification as JSON to a URL, signed the way Standard Webhooks describes.",
      ),
    ).toBeInTheDocument();
    const url = screen.getByRole("textbox", { name: /^URL/ });
    expect(url).toHaveAttribute("placeholder", "https://hooks.example.com/alerts");
    expect(screen.getByText("Where each notification is posted.")).toBeInTheDocument();
    expect(screen.getByLabelText("Signing secret")).toHaveAttribute("type", "password");
    expect(screen.queryByText(/The panel's/)).toBeNull();
  });

  it("keeps why a test didn't get through on the page, to fix it by", async () => {
    const user = userEvent.setup();
    let channelWorks = false;
    let relayWorks = false;
    const notSent = (reason: string, where: string) => ({
      code: "notify.not_sent",
      params: { reason, where },
      message: `It couldn't be sent: ${reason}. Check the ${where === "relay" ? "mail relay's" : "channel's"} settings.`,
    });
    const answered = (output: unknown) =>
      json({ ...preview("Send a test", { risk: "low" }), dryRun: false, changes: [{ output }] });
    const api = fakeApi({
      ...shell,
      "GET /api/v1/notifications/preferences": () => json({ email: true }),
      "POST /api/v1/notifications/preferences/test": () =>
        json(
          {
            type: "about:blank",
            status: 409,
            code: "notify.no_address",
            detail: "Your profile has no email address to send it to.",
          },
          409,
        ),
      "GET /api/v1/core/notification-channels": () =>
        json({
          items: [
            {
              id: "nch_1",
              kind: "core.notification_channel",
              revision: 1,
              generation: 1,
              scope: { level: "server" },
              createdAt: "2026-10-15T12:00:00Z",
              updatedAt: "2026-10-15T12:00:00Z",
              spec: { name: "Ops on ntfy", type: "ntfy" },
            },
          ],
        }),
      "POST /api/v1/core/notification-channels/nch_1/actions/test": () => {
        if (channelWorks) {
          return answered({ notification: { id: "ntf_2", state: "sent" } });
        }
        const failure = notSent("the server answered 401 Unauthorized", "channel");
        return answered({
          notification: {
            id: "ntf_1",
            state: "failed",
            lastError: failure.message,
            lastErrorCode: failure.code,
            lastErrorParams: failure.params,
          },
        });
      },
      "GET /api/v1/core/mail-relays": () =>
        json({
          items: [
            {
              id: "smtp_1",
              kind: "core.smtp_relay",
              revision: 1,
              generation: 1,
              scope: { level: "server" },
              createdAt: "2026-10-15T12:00:00Z",
              updatedAt: "2026-10-15T12:00:00Z",
              spec: { host: "smtp.example.com", from: "panel@example.com", security: "starttls" },
              status: {},
            },
          ],
        }),
      "POST /api/v1/core/mail-relays/smtp_1/actions/test": () => {
        if (relayWorks) {
          return answered({ sent: true });
        }
        const failure = notSent("the relay refused the connection", "relay");
        return answered({
          sent: false,
          error: failure.message,
          errorCode: failure.code,
          errorParams: failure.params,
        });
      },
      "GET /api/v1/notifications": () => json({ notifications: [] }),
      "GET /api/v1/notifications/types": () => json({ types: [] }),
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/notifications" });

    await user.click(await screen.findByRole("button", { name: "Email me a test" }));
    expect(
      await screen.findByText("The test couldn't be sent to your email address"),
    ).toBeInTheDocument();
    expect(
      screen.getByText("Your profile has no email address to send it to."),
    ).toBeInTheDocument();

    const channels = await screen.findByRole("table", { name: "Channels" });
    await user.click(within(channels).getByRole("button", { name: "Send a test" }));
    const reached = await screen.findByText("The test didn't reach Ops on ntfy");
    const channelAlert = reached.closest("[role=alert]");
    expect(channelAlert).toHaveTextContent(
      "It couldn't be sent: the server answered 401 Unauthorized. Check the channel's settings.",
    );
    expect(channelAlert).not.toHaveTextContent(/: It/);

    await user.type(screen.getByRole("textbox", { name: "Send a test to" }), "ada@example.com");
    await user.click(screen.getByRole("button", { name: "Send a test email" }));
    const relayAlert = (
      await screen.findByText("The relay didn't take the test email for ada@example.com")
    ).closest("[role=alert]");
    expect(relayAlert).toHaveTextContent(
      "It couldn't be sent: the relay refused the connection. Check the mail relay's settings.",
    );

    // Each stays until a test gets through.
    channelWorks = true;
    relayWorks = true;
    await user.click(within(channels).getByRole("button", { name: "Send a test" }));
    await waitFor(() =>
      expect(screen.queryByText("The test didn't reach Ops on ntfy")).not.toBeInTheDocument(),
    );
    expect(await screen.findByText("The test went through.")).toBeInTheDocument();
    expect(
      screen.getByText("The relay didn't take the test email for ada@example.com"),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Send a test email" }));
    expect(
      await screen.findByText("The relay took the test email for ada@example.com."),
    ).toBeInTheDocument();
    expect(
      screen.queryByText("The relay didn't take the test email for ada@example.com"),
    ).not.toBeInTheDocument();
    expect(screen.getByText("The test couldn't be sent to your email address")).toBeInTheDocument();
  });

  it("keeps each channel busy until its own test is done", async () => {
    const user = userEvent.setup();
    const answers = new Map<string, (response: Response) => void>();
    const channel = (id: string, name: string) => ({
      id,
      kind: "core.notification_channel",
      revision: 1,
      generation: 1,
      scope: { level: "server" },
      createdAt: "2026-10-15T12:00:00Z",
      updatedAt: "2026-10-15T12:00:00Z",
      spec: { name, type: "ntfy" },
    });
    const waiting = (id: string) => () =>
      new Promise<Response>((resolve) => {
        answers.set(id, resolve);
      });
    const sent = (id: string) =>
      json({
        ...preview("Send a test", { risk: "low" }),
        dryRun: false,
        changes: [{ output: { notification: { id, state: "sent" } } }],
      });
    const api = fakeApi({
      ...shell,
      "GET /api/v1/notifications/preferences": () => json({ email: true }),
      "GET /api/v1/core/notification-channels": () =>
        json({ items: [channel("nch_1", "Ops on ntfy"), channel("nch_2", "On call on ntfy")] }),
      "POST /api/v1/core/notification-channels/nch_1/actions/test": waiting("nch_1"),
      "POST /api/v1/core/notification-channels/nch_2/actions/test": waiting("nch_2"),
      "GET /api/v1/core/mail-relays": () => json({ items: [] }),
      "GET /api/v1/notifications": () => json({ notifications: [] }),
      "GET /api/v1/notifications/types": () => json({ types: [] }),
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/notifications" });
    const channels = await screen.findByRole("table", { name: "Channels" });
    const [ops, onCall] = within(channels).getAllByRole("button", { name: "Send a test" });
    if (!ops || !onCall) {
      throw new Error("a channel has no test");
    }
    await user.click(ops);
    await waitFor(() => expect(answers.has("nch_1")).toBe(true));
    await user.click(onCall);
    await waitFor(() => expect(answers.has("nch_2")).toBe(true));
    // The first is still under way, and can't be sent a second time.
    expect(ops).toBeDisabled();
    expect(ops).toHaveAttribute("aria-busy", "true");
    expect(onCall).toBeDisabled();

    answers.get("nch_1")?.(sent("ntf_1"));
    await waitFor(() => expect(ops).toBeEnabled());
    // The second waits for its own answer.
    expect(onCall).toBeDisabled();
    expect(onCall).toHaveAttribute("aria-busy", "true");
    answers.get("nch_2")?.(sent("ntf_2"));
    await waitFor(() => expect(onCall).toBeEnabled());
    expect(ops).not.toHaveAttribute("aria-busy");
  });

  it("says when personal notifications aren't available, and hides what you may not see", async () => {
    const forbidden = () =>
      json(
        { type: "about:blank", status: 403, code: "notify.not_a_person", title: "Forbidden" },
        403,
      );
    const api = fakeApi({
      ...shell,
      "GET /api/v1/notifications/preferences": forbidden,
      "GET /api/v1/core/notification-channels": () =>
        json(
          { type: "about:blank", status: 403, code: "core.forbidden", params: { action: "read" } },
          403,
        ),
      "GET /api/v1/core/mail-relays": () =>
        json(
          { type: "about:blank", status: 403, code: "core.forbidden", params: { action: "read" } },
          403,
        ),
      "GET /api/v1/notifications": () => json({ notifications: [] }),
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/notifications" });
    expect(
      await screen.findByText("Personal notifications aren't available here"),
    ).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Channels" })).not.toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Mail relay" })).not.toBeInTheDocument();
  });
});

describe("the updates page", () => {
  it("shows the release found and previews installing it", async () => {
    const user = userEvent.setup();
    const calls: string[] = [];
    const api = fakeApi({
      ...shell,
      "GET /api/v1/core/update-settings": () =>
        json({
          items: [
            {
              id: "upd_1",
              kind: "core.update_settings",
              revision: 2,
              generation: 1,
              scope: { level: "server" },
              createdAt: "2026-10-15T12:00:00Z",
              updatedAt: "2026-10-15T12:00:00Z",
              spec: { channel: "stable" },
              status: {
                running: "1.2.0",
                available: {
                  tag: "v1.3.0",
                  version: "1.3.0",
                  channel: "stable",
                  published: "2026-10-14T09:00:00Z",
                  notesUrl: "https://github.com/vilanobeachflorida/racksail/releases/tag/v1.3.0",
                  asset: {
                    name: "racksail-linux-amd64",
                    url: "https://example.com/r",
                    size: 1,
                    sha256: "a",
                  },
                },
                os: { codename: "trixie", version: "13", next: "forky" },
              },
            },
          ],
        }),
      "POST /api/v1/core/update-settings/upd_1/actions/install": async (request) => {
        calls.push(
          `install ${new URL(request.url).search} ${JSON.stringify(await request.json())}`,
        );
        return json(preview("Install Racksail 1.3.0", { risk: "high" }));
      },
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/updates" });
    expect(await screen.findByRole("heading", { level: 1, name: "Updates" })).toBeInTheDocument();
    expect(await screen.findByText("Racksail 1.3.0 is available")).toBeInTheDocument();
    expect(screen.getByText("This server runs Racksail 1.2.0.")).toBeInTheDocument();
    expect(screen.getByText("This server runs Debian 13 (trixie).")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Preview upgrading to forky" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Preview installing it" }));
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    expect(calls).toEqual(['install ?dryRun=true {"version":"1.3.0"}']);
  });

  it("asks for the release's name, not an id, before upgrading Debian", async () => {
    const user = userEvent.setup();
    const api = fakeApi({
      ...shell,
      "GET /api/v1/kinds": () =>
        json({
          kinds: [
            {
              name: "core.update_settings",
              module: "core",
              title: "Update settings",
              plural: "update-settings",
              prefix: "upd",
              scope: "server",
              actions: [
                {
                  name: "upgrade_os",
                  title: "Upgrade Debian",
                  summary: "Upgrade Debian to its next major release",
                  risk: "critical",
                },
              ],
              ui: { titleField: "channel", hidden: true },
            },
          ],
        }),
      "GET /api/v1/core/update-settings": () =>
        json({
          items: [
            {
              id: "upd_01m8t9hfx6fmsvr5yfwca8bs1y",
              kind: "core.update_settings",
              revision: 2,
              generation: 1,
              scope: { level: "server" },
              createdAt: "2026-10-15T12:00:00Z",
              updatedAt: "2026-10-15T12:00:00Z",
              spec: { channel: "stable" },
              status: {
                running: "1.2.0",
                os: { codename: "trixie", version: "13", next: "forky" },
              },
            },
          ],
        }),
      "POST /api/v1/core/update-settings/upd_01m8t9hfx6fmsvr5yfwca8bs1y/actions/upgrade_os": () =>
        json(
          preview("Upgrade Debian to forky", {
            risk: "critical",
            snapshot: true,
            changes: [
              {
                op: "action",
                action: "upgrade_os",
                kind: "core.update_settings",
                id: "upd_01m8t9hfx6fmsvr5yfwca8bs1y",
                scope: { level: "server" },
                source: { type: "request" },
                before: { channel: "stable" },
                after: { channel: "stable" },
              },
            ],
            effects: [{ type: "package", action: "update-index", target: "apt" }],
          }),
        ),
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/updates" });
    await user.click(await screen.findByRole("button", { name: "Preview upgrading to forky" }));
    const dialog = await screen.findByRole("dialog");
    // The action and the update settings in words, by their channel, with
    // no id to read.
    expect(await within(dialog).findByText("Upgrade Debian")).toBeInTheDocument();
    expect(within(dialog).getByText("Update settings")).toBeInTheDocument();
    expect(await within(dialog).findByText("stable")).toBeInTheDocument();
    expect(within(dialog).getByText("Update index")).toBeInTheDocument();
    expect(within(dialog).queryByText(/upd_01m8|upgrade_os|update-index/)).toBeNull();
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));
    const confirm = await screen.findByRole("alertdialog", { name: "Upgrade Debian to forky?" });
    expect(confirm).toHaveTextContent("Type forky to confirm");
    expect(confirm).toHaveTextContent("It removes no data. A snapshot is taken first.");
    const upgrade = within(confirm).getByRole("button", { name: "Upgrade Debian to forky" });
    expect(upgrade).toBeDisabled();
    await user.type(within(confirm).getByRole("textbox"), "forky");
    expect(upgrade).toBeEnabled();
  });

  it("says how Debian's packages are kept up to date and saves the settings", async () => {
    const user = userEvent.setup();
    let saved: Record<string, unknown> | undefined;
    const calls: string[] = [];
    const api = fakeApi({
      ...shell,
      "GET /api/v1/core/update-settings": () =>
        json({
          items: [
            {
              id: "upd_1",
              kind: "core.update_settings",
              revision: 2,
              generation: 1,
              scope: { level: "server" },
              createdAt: "2026-10-15T12:00:00Z",
              updatedAt: "2026-10-15T12:00:00Z",
              spec: { channel: "stable", packages: { security: true } },
              status: {
                running: "1.2.0",
                os: {
                  codename: "trixie",
                  version: "13",
                  rebootRequired: true,
                  rebootReasons: ["kernel 6.12.48+deb13-amd64 is installed"],
                  rebootAt: "2026-10-16T04:00:00Z",
                },
                packages: { at: "2026-10-15T03:10:00Z", upgraded: 3 },
              },
            },
          ],
        }),
      "PUT /api/v1/core/update-settings/upd_1": async (request) => {
        saved = (await request.json()) as Record<string, unknown>;
        return json(preview("Change the update settings"));
      },
      "POST /api/v1/core/update-settings/upd_1/actions/upgrade_packages": (request) => {
        calls.push(`upgrade_packages ${new URL(request.url).search}`);
        return json(preview("Upgrade the server's packages"));
      },
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/updates" });
    const debian = await screen.findByRole("region", { name: "Debian" });
    expect(
      within(debian).getByText("The server needs a reboot to finish an upgrade."),
    ).toBeInTheDocument();
    expect(within(debian).getByText("kernel 6.12.48+deb13-amd64 is installed")).toBeInTheDocument();
    expect(within(debian).getByText(/The server reboots by itself/)).toBeInTheDocument();
    expect(
      within(debian).getByText(/The last upgrade of the packages, .*, installed 3 updates\./),
    ).toBeInTheDocument();
    await user.click(
      within(debian).getByRole("button", { name: "Preview upgrading the packages" }),
    );
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    expect(calls).toEqual(["upgrade_packages ?dryRun=true"]);
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());

    const security = screen.getByRole("switch", {
      name: "Install Debian's security updates as they come out",
    });
    expect(security).toBeChecked();
    // The window shows once updates install on a schedule.
    expect(screen.queryByLabelText("From")).toBeNull();
    await user.click(
      screen.getByRole("switch", {
        name: "Install every other update once a day, after snapshots of the system",
      }),
    );
    expect(screen.getByLabelText("From")).toBeInTheDocument();
    await user.click(
      screen.getByRole("switch", { name: "Reboot by itself when an update needs it" }),
    );
    // Time fields take a whole value at once, as a browser's picker gives it.
    fireEvent.change(screen.getByLabelText("Reboot at (UTC)"), { target: { value: "02:30" } });
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() => expect(saved).toBeDefined());
    const spec = (saved as { spec: Record<string, unknown> }).spec;
    expect(spec.packages).toEqual({
      security: true,
      scheduled: true,
      reboot: true,
      rebootTime: "02:30",
    });
    // The window the form showed is the one it saves, in the person's zone.
    expect(spec.window).toEqual({
      start: "03:00",
      end: "05:00",
      timeZone: new Intl.DateTimeFormat().resolvedOptions().timeZone,
    });
  });
});

describe("the notifications page, live", () => {
  it("follows the relay's status without losing what you're typing", async () => {
    const user = userEvent.setup();
    const { live, sources } = fakeLive();
    let lastSent: string | undefined;
    let reads = 0;
    const api = fakeApi({
      ...shell,
      "GET /api/v1/notifications/preferences": () => json({ email: false }),
      "GET /api/v1/core/notification-channels": () => json({ items: [] }),
      "GET /api/v1/core/mail-relays": () => {
        reads++;
        return json({
          items: [
            {
              id: "smtp_1",
              kind: "core.smtp_relay",
              revision: 1,
              generation: 1,
              scope: { level: "server" },
              createdAt: "2026-10-15T12:00:00Z",
              updatedAt: "2026-10-15T12:00:00Z",
              spec: { host: "smtp.example.com", from: "panel@example.com", security: "starttls" },
              status: lastSent ? { lastSent } : {},
            },
          ],
        });
      },
      "GET /api/v1/notifications": () => json({ notifications: [] }),
    });
    renderShell({
      modules: [],
      messages: shellMessages,
      api,
      path: "/settings/notifications",
      live,
    });
    const host = await screen.findByRole("textbox", { name: "Server" });
    await waitFor(() => expect(host).toHaveValue("smtp.example.com"));
    await user.clear(host);
    await user.type(host, "relay.example.net");
    const stream = await waitFor(() => {
      const found = sources.find((s) => s.url === "/api/v1/resources/stream");
      expect(found).toBeDefined();
      return found;
    });
    // An email went out: the relay's status changed, its settings didn't.
    const before = reads;
    lastSent = "2026-10-16T08:00:00Z";
    stream?.emit("notice", { op: "status", id: "smtp_1", kind: "core.smtp_relay", phase: "ready" });
    expect(await screen.findByText(/The last email went out/)).toBeInTheDocument();
    expect(reads).toBeGreaterThan(before);
    expect(screen.getByRole("textbox", { name: "Server" })).toHaveValue("relay.example.net");
  });

  // The log reads again in real time, a second after a delivery is due and
  // two after the timeline moves, which with the waits for both takes more
  // than Vitest's usual five seconds on a slow runner.
  it("reads the delivery log again as events arrive and waiting deliveries come due", {
    timeout: 15_000,
  }, async () => {
    const { live, sources } = fakeLive();
    const ago = (ms: number) => new Date(Date.now() - ms).toISOString();
    const delivery = (id: string, title: string, state: string, extra = {}) => ({
      id,
      title,
      state,
      severity: "warning",
      attemptCount: 0,
      person: "usr_1",
      createdAt: ago(60_000),
      ...extra,
    });
    // Held for quiet hours, which have just ended.
    let log = [delivery("ntf_1", "Backup failed", "held", { nextAttempt: ago(500) })];
    let reads = 0;
    const api = fakeApi({
      ...shell,
      "GET /api/v1/notifications/preferences": () => json({ email: true }),
      "GET /api/v1/core/notification-channels": () => json({ items: [] }),
      "GET /api/v1/core/mail-relays": () => json({ items: [] }),
      "GET /api/v1/notifications": () => {
        reads++;
        return json({ notifications: log });
      },
    });
    renderShell({
      modules: [],
      messages: shellMessages,
      api,
      path: "/settings/notifications",
      live,
    });
    expect(await screen.findByText("Held for quiet hours")).toBeInTheDocument();
    expect(screen.getByRole("table", { name: "Sent" })).toBeInTheDocument();
    log = [delivery("ntf_1", "Backup failed", "merged", { finishedAt: ago(0) })];
    expect(await screen.findByText("In a summary")).toBeInTheDocument();

    // Events turn into deliveries; however many arrive at once, the log
    // reads again once.
    const events = sources.find((s) => s.url.includes("/api/v1/events/stream"));
    expect(events).toBeDefined();
    const before = reads;
    log = [delivery("ntf_2", "The disk is almost full", "sent"), ...log];
    for (const id of ["evt_1", "evt_2", "evt_3"]) {
      events?.emit("event", {
        id,
        type: "storage.disk.filling",
        time: ago(0),
        severity: "warning",
        scope: { level: "server" },
        message: "The disk is almost full.",
      });
    }
    expect(await screen.findByText("The disk is almost full")).toBeInTheDocument();
    expect(reads).toBe(before + 1);
  });
});

describe("the settings index", () => {
  it("links the server's settings", async () => {
    renderShell({ modules: [], messages: shellMessages, api: fakeApi(shell), path: "/settings" });
    for (const name of ["Modules", "Rules", "Updates", "Notifications"]) {
      expect(await screen.findByRole("link", { name: new RegExp(`^${name}`) })).toBeInTheDocument();
    }
  });
});
