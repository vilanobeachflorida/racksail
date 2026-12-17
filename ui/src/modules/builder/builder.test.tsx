import { parse, TYPE } from "@formatjs/icu-messageformat-parser";
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { describe, expect, it } from "vitest";
import type { ApiClient } from "@/lib/api/client";
import { shellMessages } from "@/lib/i18n";
import { pseudoMessage } from "@/lib/pseudo";
import type { ResourceContext } from "@/modules/types";
import { axeTimeout, axeViolations } from "@/test/axe";
import { fakeApi, json, renderShell, renderWithProviders } from "@/test/render";
import type { Recipe } from "./api";
import BuildsCard from "./cards/builds";
import { loadBuilderMessages } from "./catalog";
import {
  changeVersion,
  draftOf,
  followLine,
  newDraft,
  type Offer,
  sameBuild,
  specOf,
  toggleExtension,
  versionOf,
  versionsOf,
} from "./editor";
import builder from "./index";
import messagesEntry from "./messages/en.json";
import errorMessages from "./messages/errors/en.json";
import messagesRest from "./messages/rest/en.json";
import { loadOptionMessages } from "./options";
import optionMessages from "./options/messages/en.json";
import screenMessages from "./screens/messages/en.json";
import SiteRuntimeTab from "./tabs/site-runtime";

const messages = { ...messagesEntry, ...messagesRest };

const offers: Offer[] = [
  {
    runtime: "php",
    title: "PHP",
    versions: [
      {
        version: "7.4.33",
        line: "7.4",
        endOfLife: true,
        debian: "buster",
        downloadBytes: 10420144,
        included: ["ctype", "json"],
        extensions: [
          { name: "intl", summary: "Internationalization through ICU", available: true },
          { name: "mbstring", summary: "Multibyte strings", available: true },
          {
            name: "mailparse",
            summary: "Email message parsing",
            available: true,
            versions: ["3.2.0"],
            requires: ["mbstring"],
          },
          {
            name: "redis",
            summary: "Redis and Valkey client",
            available: true,
            versions: ["6.3.0"],
          },
        ],
        flags: [{ name: "zts", summary: "Thread safety", available: true }],
      },
      {
        version: "8.5.11",
        line: "8.5",
        debian: "trixie",
        downloadBytes: 14469364,
        included: ["ctype", "json"],
        extensions: [
          { name: "intl", summary: "Internationalization through ICU", available: true },
          {
            name: "imap",
            summary: "IMAP, POP3 and NNTP mailboxes",
            available: false,
            reason: "needs_package",
            params: { extension: "imap", package: "c-client", debian: "13" },
            message: "imap needs c-client, which Debian 13 doesn't have.",
            versions: ["1.0.3"],
          },
          {
            name: "redis",
            summary: "Redis and Valkey client",
            available: true,
            versions: ["6.3.0", "6.2.0"],
          },
        ],
        flags: [{ name: "zts", summary: "Thread safety", available: true }],
      },
    ],
  },
  {
    runtime: "node",
    title: "Node.js",
    versions: [{ version: "24.22.0", line: "24", debian: "trixie" }],
  },
];

const hash = "1aa4210709c2eca3f6288662ccfdd38f2662038ad8d8dbf32ee0da0b7714cd74";

const recipe: Recipe = {
  id: "brcp_01jz0000000000000000000001",
  kind: "builder.recipe",
  scope: { level: "server" },
  generation: 2,
  revision: 2,
  createdAt: "2026-10-15T12:00:00Z",
  updatedAt: "2026-10-15T12:00:00Z",
  spec: {
    runtime: "php",
    version: "8.5.11",
    extensions: [{ name: "intl" }, { name: "redis", version: "6.3.0" }],
  },
  status: {
    phase: "pending",
    hash,
    link: "/opt/racksail/runtimes/current/brcp_01jz0000000000000000000001",
    active: {
      hash: "aa".repeat(32),
      path: `/opt/racksail/runtimes/builds/${"aa".repeat(32)}`,
      source: "prebuilt",
      size: 58_000_000,
      since: "2026-10-14T12:00:00Z",
      recipe: { runtime: "php", version: "8.5.11", extensions: [{ name: "intl" }] },
    },
    previous: {
      hash: "bb".repeat(32),
      path: `/opt/racksail/runtimes/builds/${"bb".repeat(32)}`,
      recipe: { runtime: "php", version: "8.5.11" },
    },
    build: { hash, job: "job_build", state: "running", source: "local", root: "trixie" },
  },
};

describe("the build form's logic", () => {
  it("starts at the newest line upstream still fixes, following its releases", () => {
    expect(newDraft(offers).version).toBe("8.5");
    expect(versionOf(offers, "php", "8.5")?.version).toBe("8.5.11");
  });

  it("offers each line's newest release, and keeps a pinned older one", () => {
    const older: Offer[] = [
      {
        runtime: "php",
        title: "PHP",
        versions: [
          { version: "8.4.25", line: "8.4", debian: "bookworm" },
          { version: "8.4.26", line: "8.4", debian: "bookworm", latest: true },
          { version: "8.5.11", line: "8.5", debian: "trixie", latest: true },
        ],
      },
    ];
    expect(versionsOf(older, "php").map((v) => v.version)).toEqual(["8.5.11", "8.4.26"]);
    expect(versionOf(older, "php", "8.4")?.version).toBe("8.4.26");
    expect(versionOf(older, "php", "8.4.25")?.version).toBe("8.4.25");
    const pinned = followLine({ ...newDraft(older), version: "8.4" }, older, false);
    expect(pinned.version).toBe("8.4.26");
    expect(followLine(pinned, older, true).version).toBe("8.4");
    // Moving a draft that follows its line follows the new one.
    expect(changeVersion({ ...pinned, version: "8.4" }, older, "8.5.11").draft.version).toBe("8.5");
    expect(changeVersion(pinned, older, "8.5.11").draft.version).toBe("8.5.11");
  });

  it("follows the major version of Node.js", () => {
    const node: Offer[] = [
      {
        runtime: "node",
        title: "Node.js",
        versions: [
          { version: "22.23.3", line: "22", debian: "trixie", latest: true },
          { version: "24.22.0", line: "24", debian: "trixie" },
          { version: "24.24.0", line: "24", debian: "trixie", latest: true },
        ],
      },
    ];
    expect(versionsOf(node, "node").map((v) => v.version)).toEqual(["24.24.0", "22.23.3"]);
    const draft = newDraft(node, "node");
    expect(draft.version).toBe("24");
    expect(versionOf(node, "node", "24")?.version).toBe("24.24.0");
    expect(followLine(draft, node, false).version).toBe("24.24.0");
    // One that names the minor version stays on it.
    expect(versionOf(node, "node", "24.22")?.version).toBe("24.22.0");
  });

  it("brings what an extension needs along, with default releases", () => {
    const v = versionOf(offers, "php", "7.4.33");
    if (!v) {
      throw new Error("no 7.4");
    }
    const draft = toggleExtension({ ...newDraft(offers), version: "7.4.33" }, v, "mailparse", true);
    expect(draft.extensions).toEqual({ mailparse: "3.2.0", mbstring: "" });
    expect(toggleExtension(draft, v, "mailparse", false).extensions).toEqual({ mbstring: "" });
  });

  it("drops what another version can't build, and says so", () => {
    const draft = {
      ...newDraft(offers),
      version: "7.4.33",
      extensions: { mbstring: "", redis: "6.3.0" },
    };
    const moved = changeVersion(draft, offers, "8.5.11");
    expect(moved.draft.extensions).toEqual({ redis: "6.3.0" });
    expect(moved.dropped).toEqual(["mbstring"]);
  });

  it("writes settings the API takes, and knows an unchanged build", () => {
    const spec = specOf({
      runtime: "php",
      version: "8.5.11",
      extensions: { redis: "6.3.0", intl: "" },
      flags: ["zts"],
      ini: [
        { key: "memory_limit", value: "256M" },
        { key: " ", value: "ignored" },
      ],
    });
    expect(spec).toEqual({
      runtime: "php",
      version: "8.5.11",
      extensions: [{ name: "intl" }, { name: "redis", version: "6.3.0" }],
      flags: ["zts"],
      ini: { memory_limit: "256M" },
    });
    expect(sameBuild(specOf(draftOf(recipe.spec), recipe.spec), recipe.spec)).toBe(true);
    expect(sameBuild(spec, recipe.spec)).toBe(false);
  });
});

const catalog = { ...shellMessages, ...messages };

function panel(extra: Record<string, (request: Request) => Response | Promise<Response>> = {}) {
  const sent: { method: string; path: string; query: string; body?: unknown }[] = [];
  const routes: Record<string, (request: Request) => Response | Promise<Response>> = {
    "GET /api/v1/builder/recipes": () => json({ items: [recipe] }),
    [`GET /api/v1/builder/recipes/${recipe.id}`]: () => json(recipe),
    "GET /api/v1/builder/offers": () => json({ runtimes: offers }),
    "GET /api/v1/jobs/job_build": () =>
      json({
        id: "job_build",
        type: "builder.build",
        title: "Build PHP 8.5.11",
        state: "running",
        progress: { done: 2, total: 4 },
        attempt: 1,
        createdAt: "2026-10-15T12:00:00Z",
      }),
    "POST /api/v1/builder/recipes": async (request) => {
      sent.push({
        method: "POST",
        path: "/api/v1/builder/recipes",
        query: new URL(request.url).search,
        body: await request.json(),
      });
      return json({
        id: "chg_preview",
        title: "Create build recipe",
        actor: { type: "user", name: "developer", source: "ui" },
        changes: [
          { op: "create", kind: "builder.recipe", id: "brcp_new", source: { type: "request" } },
        ],
        effects: [
          {
            type: "download",
            action: "download",
            target: "php",
            source: "https://www.php.net/distributions/php-8.5.11.tar.xz",
            downloadBytes: 14469364,
          },
        ],
        risk: "low",
        estimate: { downloadBytes: 14469364, diskBytes: 0, memoryBytes: 0 },
        state: "planned",
        dryRun: true,
        createdAt: "2026-10-15T12:00:00Z",
      });
    },
    ...extra,
  };
  return { api: fakeApi(routes), sent };
}

describe("the builder's screens", () => {
  it("list the recipes with the state of their builds", { timeout: axeTimeout(1) }, async () => {
    const { api } = panel();
    renderShell({ modules: [builder], messages: catalog, path: "/builder", api });
    expect(await screen.findByRole("heading", { level: 1, name: "Builds" })).toBeInTheDocument();
    const table = await screen.findByRole("table", { name: "Builds" });
    expect(within(table).getByRole("link", { name: "PHP 8.5.11" })).toHaveAttribute(
      "href",
      `/builder/recipes/${recipe.id}`,
    );
    expect(within(table).getByText("intl, redis 6.3.0")).toBeInTheDocument();
    expect(within(table).getByText(hash.slice(0, 12))).toBeInTheDocument();
    expect(within(table).getByText("Building")).toBeInTheDocument();
    expect(await axeViolations(table)).toEqual([]);
  });

  it("offer what a version can build, and say why not for the rest", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel();
    renderShell({ modules: [builder], messages: catalog, path: "/builder/new", api });
    const form = await screen.findByRole("form", { name: "Preview the build" });
    const imap = await within(form).findByRole("checkbox", { name: /imap/ });
    expect(imap).toBeDisabled();
    expect(
      within(form).getByText("Needs c-client, which Debian 13 doesn't have."),
    ).toBeInTheDocument();
    await user.click(within(form).getByRole("checkbox", { name: /redis/ }));
    await user.click(within(form).getByRole("checkbox", { name: /intl/ }));
    await user.click(within(form).getByRole("button", { name: "Preview the build" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.query).toBe("?dryRun=true");
    expect(sent[0]?.body).toEqual({
      spec: {
        runtime: "php",
        version: "8.5",
        extensions: [{ name: "intl" }, { name: "redis", version: "6.3.0" }],
        flags: null,
      },
    });
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
  });

  it("pin a build to a release when it shouldn't follow its line", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel();
    renderShell({ modules: [builder], messages: catalog, path: "/builder/new", api });
    const form = await screen.findByRole("form", { name: "Preview the build" });
    const follow = await within(form).findByRole("switch", { name: "Follow new releases of 8.5" });
    expect(follow).toBeChecked();
    await user.click(follow);
    await user.click(within(form).getByRole("button", { name: "Preview the build" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.body).toMatchObject({ spec: { version: "8.5.11" } });
  });

  it("show a recipe's builds, its latest build's log and the way back", async () => {
    const { api } = panel({
      "GET /api/v1/jobs/job_build/logs": () =>
        json({
          lines: [
            {
              seq: 1,
              time: "2026-10-15T12:00:02Z",
              level: "INFO",
              message: "==> Configuring PHP 8.5.11",
            },
          ],
        }),
    });
    renderShell({
      modules: [builder],
      messages: catalog,
      path: `/builder/recipes/${recipe.id}`,
      api,
    });
    expect(
      await screen.findByRole("heading", { level: 1, name: /PHP 8.5.11/ }),
    ).toBeInTheDocument();
    expect(screen.getByText("Racksail's registry, prebuilt and signed")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Roll back" })).toBeInTheDocument();
    expect(screen.getByText("Building now")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open the build's job" })).toHaveAttribute(
      "href",
      "/jobs/job_build",
    );
  });

  it("say whether a build that didn't work left the one before in use", async () => {
    const failed = (switchedBack: boolean) => ({
      ...recipe,
      status: {
        ...recipe.status,
        phase: switchedBack ? "degraded" : "failed",
        switchFailed: {
          hash,
          generation: 1,
          message: "The switch's own words.",
          switchedBack,
          time: "2026-10-15T12:00:00Z",
        },
      },
    });
    for (const [back, title] of [
      [true, "The new build was switched back"],
      [false, "The new build didn't work"],
    ] as const) {
      const { api } = panel({
        [`GET /api/v1/builder/recipes/${recipe.id}`]: () => json(failed(back)),
      });
      const { unmount } = renderShell({
        modules: [builder],
        messages: catalog,
        path: `/builder/recipes/${recipe.id}`,
        api,
      });
      expect(await screen.findByText(title)).toBeInTheDocument();
      expect(screen.getAllByText("The switch's own words.").length).toBeGreaterThan(0);
      unmount();
    }
  });

  it("have words for every extension and option, loaded apart from the shell's", async () => {
    for (const offer of offers) {
      for (const version of offer.versions ?? []) {
        for (const option of version.extensions ?? []) {
          expect(optionMessages).toHaveProperty([`builder.extension.${option.name}`]);
        }
        for (const option of version.flags ?? []) {
          expect(optionMessages).toHaveProperty([`builder.flag.${offer.runtime}.${option.name}`]);
        }
      }
    }
    const ids = Object.keys(optionMessages);
    expect(ids.filter((id) => id in messages)).toEqual([]);
    for (const text of Object.values(optionMessages)) {
      // The form shows them as they are, so they are plain text.
      expect(parse(text).every((part) => part.type === TYPE.literal)).toBe(true);
    }
    expect(await loadOptionMessages("en")).toEqual(optionMessages);
    expect((await loadOptionMessages("en-XA"))["builder.extension.intl"]).toBe(
      pseudoMessage(optionMessages["builder.extension.intl"], "en-XA"),
    );
  });
});

describe("the builder's catalogs", () => {
  it("keep the screens' words apart from the shell's, with no word in two", async () => {
    const ids = [messages, screenMessages, errorMessages, optionMessages].flatMap((c) =>
      Object.keys(c),
    );
    expect(ids.filter((id, i) => ids.indexOf(id) !== i)).toEqual([]);
    expect(Object.keys(errorMessages).every((id) => id.startsWith("error.builder."))).toBe(true);
    expect(await loadBuilderMessages("en")).toEqual(screenMessages);
    expect((await loadBuilderMessages("en-XA"))["builder.site.none"]).toBe(
      pseudoMessage(screenMessages["builder.site.none"], "en-XA"),
    );
  });
});

describe("a recipe made for another resource", () => {
  const site = "site_01jz0000000000000000000009";
  const owned: Recipe = {
    ...recipe,
    scope: { level: "account", id: "acct_01jz0000000000000000000001" },
    labels: { "racksail.com/owner": site },
  };
  const kinds = () =>
    json([
      {
        name: "web.site",
        module: "web",
        prefix: "site",
        plural: "sites",
        title: "Site",
        scope: "account",
        description: "A site.",
      },
    ]);

  it("changes with it, so its screen offers no form to change it", async () => {
    const { api } = panel({
      [`GET /api/v1/builder/recipes/${recipe.id}`]: () => json(owned),
      "GET /api/v1/kinds": kinds,
    });
    renderShell({
      modules: [builder],
      messages: catalog,
      path: `/builder/recipes/${recipe.id}`,
      api,
    });
    expect(await screen.findByText(`Made for ${site}`)).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Change" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Rebuild" })).toBeInTheDocument();
  });

  it("sends whoever opens its form to what it was made for", async () => {
    const { api } = panel({
      [`GET /api/v1/builder/recipes/${recipe.id}`]: () => json(owned),
      "GET /api/v1/kinds": kinds,
    });
    renderShell({
      modules: [builder],
      messages: catalog,
      path: `/builder/recipes/${recipe.id}/edit`,
      api,
    });
    expect(await screen.findByText(`Made for ${site}`)).toBeInTheDocument();
    expect(screen.queryByRole("form")).not.toBeInTheDocument();
  });
});

describe("the build cache", () => {
  it("names each build's runtime as the panel does", async () => {
    const { api } = panel({
      "GET /api/v1/builder/caches": () =>
        json({
          items: [
            {
              id: "bcch_01jz0000000000000000000001",
              kind: "builder.cache",
              scope: { level: "server" },
              generation: 1,
              revision: 1,
              createdAt: "2026-10-15T12:00:00Z",
              updatedAt: "2026-10-15T12:00:00Z",
              spec: { keepUnusedDays: 14, keepRootsDays: 30 },
              status: {
                bytes: 58_000_000,
                bundles: [
                  {
                    hash,
                    runtime: "php",
                    version: "8.5.11",
                    path: `/opt/racksail/runtimes/builds/${hash}`,
                    size: 58_000_000,
                    inUse: true,
                  },
                ],
                roots: [
                  {
                    name: "trixie-amd64-0390dfa5",
                    debian: "trixie",
                    arch: "amd64",
                    size: 1_500_000_000,
                    created: "2026-10-15T12:00:00Z",
                  },
                ],
                sources: [{ sha256: "ab".repeat(32), size: 120_000_000 }],
              },
            },
          ],
        }),
    });
    renderShell({ modules: [builder], messages: catalog, path: "/settings/builder/cache", api });
    const builds = await screen.findByRole("table", { name: "Builds" });
    expect(within(builds).getByText("PHP 8.5.11")).toBeInTheDocument();
    expect(screen.getByText("Downloaded sources")).toBeInTheDocument();
    expect(screen.getByLabelText("Builds at once")).toBeInTheDocument();
  });
});

/** Renders a component of the module at a route of its own, as the shell would. */
function renderAlone(ui: ReactNode, api: ApiClient) {
  const root = createRootRoute({ component: () => <>{ui}</> });
  const router = createRouter({ routeTree: root, history: createMemoryHistory() });
  return renderWithProviders(<RouterProvider router={router} />, { api, messages: catalog });
}

function preview(title: string) {
  return json({
    id: "chg_preview",
    title,
    actor: { type: "user", name: "developer", source: "ui" },
    changes: [],
    effects: [],
    risk: "low",
    estimate: { downloadBytes: 0, diskBytes: 0, memoryBytes: 0 },
    state: "planned",
    dryRun: true,
    createdAt: "2026-10-15T12:00:00Z",
  });
}

describe("the home card", () => {
  it("counts what is building and what needs attention", async () => {
    const failed: Recipe = {
      ...recipe,
      id: "brcp_01jz0000000000000000000002",
      status: { phase: "failed", hash: "cc".repeat(32) },
    };
    const { api } = panel({
      "GET /api/v1/builder/recipes": () => json({ items: [recipe, failed] }),
    });
    renderAlone(<BuildsCard />, api);
    expect(await screen.findByText("2 build recipes.")).toBeInTheDocument();
    expect(screen.getByText("1 building")).toBeInTheDocument();
    expect(screen.getByText("1 needs attention")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open the builds" })).toHaveAttribute(
      "href",
      "/builder",
    );
  });
});

describe("a site's Runtime build tab", () => {
  const site = (spec: Record<string, unknown>) =>
    ({
      id: "site_01jz0000000000000000000009",
      kind: "web.site",
      scope: { level: "account", id: "acct_01jz0000000000000000000001" },
      generation: 1,
      revision: 1,
      createdAt: "2026-10-15T12:00:00Z",
      updatedAt: "2026-10-15T12:00:00Z",
      spec,
    }) as ResourceContext["resource"];

  it("shows the recipe whose build the site names", async () => {
    const { api } = panel();
    renderAlone(
      <SiteRuntimeTab kind="web.site" resource={site({ runtime: { build: hash } })} />,
      api,
    );
    expect(await screen.findByText("PHP 8.5.11")).toBeInTheDocument();
    expect(screen.getByText(`The site runs on build ${hash.slice(0, 12)}.`)).toBeInTheDocument();
    expect(screen.getByText(/This recipe makes the build the site names/)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open the recipe" })).toHaveAttribute(
      "href",
      `/builder/recipes/${recipe.id}`,
    );
  });

  it("says when the recipe has moved on to another build", async () => {
    const older = "dd".repeat(32);
    const { api } = panel({
      "GET /api/v1/builder/recipes": () =>
        json({
          items: [
            {
              ...recipe,
              status: { ...recipe.status, active: { ...recipe.status?.active, hash: older } },
            },
          ],
        }),
    });
    renderAlone(
      <SiteRuntimeTab kind="web.site" resource={site({ runtime: { build: older } })} />,
      api,
    );
    expect(
      await screen.findByText(
        `The recipe has changed since: its build is now ${hash.slice(0, 12)}. Choose it in the site's runtime settings to move the site to it.`,
      ),
    ).toBeInTheDocument();
  });

  it("finds the recipe whose previous build the site names", async () => {
    const previous = "cc".repeat(32);
    const { api } = panel({
      "GET /api/v1/builder/recipes": () =>
        json({
          items: [
            {
              ...recipe,
              status: { ...recipe.status, previous: { ...recipe.status?.active, hash: previous } },
            },
          ],
        }),
    });
    renderAlone(
      <SiteRuntimeTab kind="web.site" resource={site({ runtime: { build: previous } })} />,
      api,
    );
    expect(await screen.findByText("PHP 8.5.11")).toBeInTheDocument();
    expect(screen.queryByText("No recipe makes this site's build")).not.toBeInTheDocument();
  });

  it("warns when no recipe makes the site's build", async () => {
    const { api } = panel();
    renderAlone(
      <SiteRuntimeTab kind="web.site" resource={site({ runtime: { build: "ee".repeat(32) } })} />,
      api,
    );
    expect(await screen.findByText("No recipe makes this site's build")).toBeInTheDocument();
    expect(screen.getByText(/The site runs on build eeeeeeeeeeee\./)).toBeInTheDocument();
  });

  it("offers the registry's recipe of a build no recipe makes, after a preview", async () => {
    const orphan = "ee".repeat(32);
    const { api, sent } = panel({
      [`GET /api/v1/builder/bundles/${orphan}`]: () =>
        json({
          hash: orphan,
          ready: false,
          building: false,
          registry: {
            recipe: {
              runtime: "php",
              version: "8.3.27",
              extensions: [{ name: "intl" }, { name: "redis", version: "6.3.0" }],
            },
          },
        }),
    });
    const user = userEvent.setup();
    renderAlone(
      <SiteRuntimeTab kind="web.site" resource={site({ runtime: { build: orphan } })} />,
      api,
    );
    expect(
      await screen.findByText(
        "The site runs on build eeeeeeeeeeee, which Racksail's registry has: PHP 8.3.27 with intl and redis. Make its recipe to install the build here, its signature checked first, and to change it later.",
      ),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Make its recipe" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.query).toContain("dryRun=true");
    expect(sent[0]?.body).toMatchObject({ spec: { runtime: "php", version: "8.3.27" } });
  });

  it("shows a recipe made for the site, which its settings change", async () => {
    const id = "site_01jz0000000000000000000009";
    const { api } = panel({
      "GET /api/v1/builder/recipes": () =>
        json({ items: [{ ...recipe, labels: { "racksail.com/owner": id } }] }),
    });
    renderAlone(
      <SiteRuntimeTab kind="web.site" resource={site({ runtime: { version: "8.5" } })} />,
      api,
    );
    expect(await screen.findByText("PHP 8.5.11")).toBeInTheDocument();
    expect(screen.getByText(/The site's own settings choose its extensions/)).toBeInTheDocument();
  });

  it("says when a build made for the site didn't work for it", async () => {
    const id = "site_01jz0000000000000000000009";
    const message =
      "A service didn't start on the new build of PHP 8.5.11, so the build in use before is back: it exited.";
    const { api } = panel({
      "GET /api/v1/builder/recipes": () =>
        json({
          items: [
            {
              ...recipe,
              labels: { "racksail.com/owner": id },
              status: {
                ...recipe.status,
                switchFailed: {
                  hash,
                  generation: 1,
                  message,
                  switchedBack: true,
                  time: "2026-10-15T12:00:00Z",
                },
              },
            },
          ],
        }),
    });
    renderAlone(
      <SiteRuntimeTab
        kind="web.site"
        resource={site({ runtime: { version: "8.5", builder: true } })}
      />,
      api,
    );
    expect(
      await screen.findByText(`The latest build didn't work for the site: ${message}`),
    ).toBeInTheDocument();
  });

  it("says a site on a packaged runtime has no build", async () => {
    const { api } = panel();
    renderAlone(
      <SiteRuntimeTab kind="web.site" resource={site({ runtime: { version: "8.4" } })} />,
      api,
    );
    expect(await screen.findByText("This site runs on a packaged runtime")).toBeInTheDocument();
  });
});

describe("changing a recipe", () => {
  it("previews the new recipe as an update of the old", async () => {
    const user = userEvent.setup();
    const sent: { query: string; body: unknown }[] = [];
    const { api } = panel({
      [`PUT /api/v1/builder/recipes/${recipe.id}`]: async (request) => {
        sent.push({ query: new URL(request.url).search, body: await request.json() });
        return preview("Change build recipe");
      },
    });
    renderShell({
      modules: [builder],
      messages: catalog,
      path: `/builder/recipes/${recipe.id}/edit`,
      api,
    });
    const form = await screen.findByRole("form", { name: "Preview the change" });
    await user.click(await within(form).findByRole("checkbox", { name: /intl/ }));
    await user.click(within(form).getByRole("button", { name: "Preview the change" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.query).toBe("?dryRun=true");
    expect(sent[0]?.body).toMatchObject({
      revision: recipe.revision,
      spec: { runtime: "php", extensions: [{ name: "redis", version: "6.3.0" }] },
    });
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
  });
});

describe("cleaning the build cache up", () => {
  it("previews what goes before anything is removed", async () => {
    const user = userEvent.setup();
    const sent: { query: string; body: unknown }[] = [];
    const id = "bcch_01jz0000000000000000000001";
    const { api } = panel({
      "GET /api/v1/builder/caches": () =>
        json({
          items: [
            {
              id,
              kind: "builder.cache",
              scope: { level: "server" },
              generation: 1,
              revision: 1,
              createdAt: "2026-10-15T12:00:00Z",
              updatedAt: "2026-10-15T12:00:00Z",
              spec: { keepUnusedDays: 14, keepRootsDays: 30 },
              status: { bytes: 0 },
            },
          ],
        }),
      [`POST /api/v1/builder/caches/${id}/actions/clean`]: async (request) => {
        sent.push({ query: new URL(request.url).search, body: await request.json() });
        return preview("Clean up the build cache");
      },
    });
    renderShell({ modules: [builder], messages: catalog, path: "/settings/builder/cache", api });
    await user.click(await screen.findByRole("button", { name: "Clean up now" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toEqual({ query: "?dryRun=true", body: { all: true } });
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
  });
});
