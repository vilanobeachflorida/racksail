import { type MessageFormatElement, parse, TYPE } from "@formatjs/icu-messageformat-parser";
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ComponentType } from "react";
import { createIntl, type MessageDescriptor } from "react-intl";
import { describe, expect, it } from "vitest";
import screensCatalog from "@/app/screens/messages/en.json";
import type { Kind, Resource } from "@/app/screens/resources/kinds";
import type { ApiClient } from "@/lib/api/client";
import { shellMessages } from "@/lib/i18n";
import type { ResourceContext } from "@/modules/types";
import { fakeApi, json, renderShell, renderWithProviders } from "@/test/render";
import { changeSet } from "@/test/resources";
import type { ComparisonSpec, Suggestion, TargetPerformance } from "./api";
import PerformanceCard from "./home-card";
import performance from "./index";
import catalogEntry from "./messages/en.json";
import errors from "./messages/errors/en.json";
import catalogRest from "./messages/rest/en.json";
import screensOwn from "./messages/screens/en.json";
import { comparisonTitle } from "./parts";
import performanceRest from "./rest";
import TargetTab from "./target-tab";

const catalog = { ...catalogEntry, ...catalogRest };

const messages = { ...shellMessages, ...catalog };

function kind(name: string, module: string, plural: string, prefix: string): Kind {
  return {
    name,
    module,
    title: name,
    plural,
    prefix,
    path: `/api/v1/${module}/${plural}`,
    description: "For tests.",
    scope: "account",
    risks: { create: "low", update: "low", delete: "low" },
    actions: [],
    indexes: [],
    events: [],
    backup: { covered: true },
    ui: { titleField: "name" },
    spec: { type: "object", properties: {} },
    status: { type: "object", properties: {} },
    inputs: {},
    outputs: {},
  } as unknown as Kind;
}

const kinds = [
  kind("performance.profile", "performance", "profiles", "perfprof"),
  kind("performance.preset", "performance", "presets", "perfset"),
  kind("performance.comparison", "performance", "comparisons", "perfcmp"),
  kind("performance.capacity_test", "performance", "capacity-tests", "perfload"),
  kind("performance.object_cache", "performance", "object-caches", "perfobj"),
  kind("performance.image_optimization", "performance", "image-optimizations", "perfimg"),
  kind("web.site", "web", "sites", "site"),
];

const account = { level: "account", id: "acct_01" } as const;

function resource(id: string, kindName: string, spec: unknown, status: unknown = {}): Resource {
  return {
    id,
    kind: kindName,
    scope: account,
    generation: 1,
    revision: 2,
    createdAt: "2026-10-26T09:00:00Z",
    updatedAt: "2026-10-26T09:00:00Z",
    labels: {},
    spec,
    status,
  } as unknown as Resource;
}

const site = resource(
  "site_01",
  "web.site",
  { name: "shop", stack: "php", framework: "wordpress", php: { workers: 4 } },
  { phase: "ready", hosts: ["shop.example.com", "*.example.com"] },
);

const suggestion: Suggestion = {
  id: "sug_0011",
  rule: "php-workers-saturated",
  target: "site_01",
  targetKind: "web.site",
  targetName: "shop",
  scope: account,
  severity: "high",
  risk: "low",
  title: "Raise PHP workers from 4 to 6",
  params: { from: "4", to: "6", times: "48", variant: "more", more: "2", requestMB: "48" },
  evidence: [
    { metric: "php.saturated", value: 48, unit: "count", window: "day" },
    { metric: "php.workers.peak", value: 4, threshold: 4, unit: "count", window: "day" },
  ],
  impact: {
    metric: "app.time.p95",
    from: 900,
    to: 630,
    text: "Up to 2 more requests answered at once, so fewer wait for a worker; each takes about 48 MB more while it runs.",
  },
  changes: [{ path: "php.workers", before: 4, after: 6 }],
  firstSeen: "2026-10-26T10:00:00Z",
};

const performanceOfShop: TargetPerformance = {
  target: "site_01",
  kind: "web.site",
  name: "shop",
  scope: account,
  findings: {
    at: "2026-10-26T11:55:00Z",
    state: "measured",
    suggestions: [suggestion],
    slowRequests: [
      {
        method: "GET",
        path: "/shop",
        count: 30,
        totalMs: 60_000,
        maxMs: 4_500,
        lastSeen: "2026-10-26T11:50:00Z",
      },
    ],
  },
  points: [
    { at: "2026-10-26T11:50:00Z", values: { "app.time.p95": 950, "php.workers.active": 4 } },
    { at: "2026-10-26T11:55:00Z", values: { "app.time.p95": 900, "php.workers.active": 4 } },
  ],
  metrics: [
    { name: "app.time.p95", title: "95th percentile response time", unit: "ms", better: "lower" },
    { name: "php.workers.active", title: "PHP workers busy", unit: "count", better: "neither" },
  ],
} as TargetPerformance;

/** Renders a part of the module where its links work, against a fake API. */
function renderPart<P extends object>(Part: ComponentType<P>, props: P, api: ApiClient) {
  const root = createRootRoute({ component: () => <Part {...props} /> });
  const router = createRouter({
    routeTree: root,
    history: createMemoryHistory({ initialEntries: ["/"] }),
  });
  return renderWithProviders(<RouterProvider router={router} />, {
    api,
    messages: { ...messages, ...screensCatalog, ...screensOwn },
  });
}

/** Every message the module's entry and its rest name, wherever they show. */
function descriptors(): MessageDescriptor[] {
  const out: MessageDescriptor[] = [performance.name, performanceRest.description];
  for (const n of performance.nav ?? []) out.push(n.label);
  for (const r of performance.routes ?? []) out.push(r.title);
  for (const c of performance.homeCards ?? []) out.push(c.title);
  for (const s of performanceRest.settings ?? []) {
    out.push(s.title);
    if (s.description) out.push(s.description);
  }
  for (const c of performanceRest.commands ?? []) out.push(c.label);
  for (const t of performanceRest.tabs ?? []) out.push(t.title);
  for (const c of performanceRest.resourceCommands ?? []) out.push(c.label);
  for (const h of performanceRest.assistantHints ?? [])
    out.push(h.description, ...(h.examples ?? []));
  for (const p of performanceRest.inbox ?? []) {
    for (const code of p.codes) {
      for (const a of p.actions({
        id: `performance.${code}.site_01`,
        code,
        source: "performance",
        subject: "site_01",
        category: "resource",
        severity: "warning",
        scope: account,
        time: "2026-10-26T09:00:00Z",
        title: "shop",
        version: "1",
        actions: [],
      })) {
        out.push(a.label);
      }
    }
  }
  return out;
}

/** Values for every argument a message names, of the type it takes. */
function valuesFor(elements: MessageFormatElement[], out: Record<string, string | number> = {}) {
  for (const el of elements) {
    if (el.type === TYPE.plural || el.type === TYPE.number) {
      out[el.value] = 2;
    } else if (el.type === TYPE.argument || el.type === TYPE.select) {
      out[el.value] ??= "word";
    }
    if (el.type === TYPE.plural || el.type === TYPE.select) {
      for (const option of Object.values(el.options)) {
        valuesFor(option.value, out);
      }
    }
  }
  return out;
}

describe("the performance module", () => {
  it("has every message its entry names", () => {
    const missing = descriptors()
      .map((d) => String(d.id))
      .filter((id) => !Object.hasOwn(catalog, id));
    expect(missing).toEqual([]);
  });

  it("keeps its messages under its own id, each in one catalog", () => {
    for (const id of [...Object.keys(catalog), ...Object.keys(screensOwn)]) {
      expect(id.startsWith("performance."), id).toBe(true);
    }
    for (const id of Object.keys(errors)) {
      expect(id.startsWith("error.performance."), id).toBe(true);
    }
    expect(Object.keys(catalogRest).filter((id) => Object.hasOwn(catalogEntry, id))).toEqual([]);
    expect(Object.keys(screensOwn).filter((id) => Object.hasOwn(catalog, id))).toEqual([]);
  });

  it("has the inbox's words for every item it finds", () => {
    for (const code of ["suggestions", "worse"]) {
      expect(Object.hasOwn(catalog, `performance.inbox.${code}`), code).toBe(true);
      expect(Object.hasOwn(catalog, `performance.inbox.${code}.message`), code).toBe(true);
    }
  });

  it("says its inbox items in its own words, as the panel's English does", () => {
    const intl = createIntl({
      locale: "en",
      messages: catalog,
      onError: (error) => {
        throw error;
      },
    });
    const worse = (params: Record<string, string>) =>
      intl.formatMessage(
        { id: "performance.inbox.worse" },
        {
          what: "change",
          rule: "",
          target: "",
          title: "",
          app: "",
          from: "",
          to: "",
          server: "",
          ...params,
        },
      );
    expect(
      worse({ what: "rule", rule: "php_workers_saturated", target: "shop", from: "4", to: "6" }),
    ).toBe("Raising the PHP workers of shop from 4 to 6 made things worse");
    expect(worse({ what: "preset", app: "WooCommerce", target: "shop" })).toBe(
      "The WooCommerce preset on shop made things worse",
    );
    expect(worse({ what: "page_cache", rule: "page_cache", target: "shop" })).toBe(
      "Turning on the page cache of shop made things worse",
    );
    expect(
      worse({
        what: "rule",
        rule: "db_connections_near_limit",
        target: "main",
        server: "main",
        from: "100",
        to: "150",
      }),
    ).toBe("Letting main take 150 connections made things worse");
    expect(worse({ what: "manual", target: "shop", title: "Moved the uploads" })).toBe(
      "Moved the uploads made things worse",
    );
    expect(worse({ what: "rule", rule: "some_future_rule", target: "shop" })).toBe(
      "A change to shop made things worse",
    );
    const suggestions = (params: Record<string, string>) =>
      intl.formatMessage(
        { id: "performance.inbox.suggestions" },
        { rule: "", target: "", title: "", from: "", to: "", share: "", server: "", ...params },
      );
    expect(suggestions({ rule: "php_workers_saturated", target: "shop", from: "4", to: "6" })).toBe(
      "Raise PHP workers from 4 to 6, for shop",
    );
    expect(suggestions({ rule: "server_errors", target: "shop", share: "12.5" })).toBe(
      "12.5% of the site's requests in the last day were server errors, for shop",
    );
    expect(suggestions({ rule: "some_future_rule", target: "shop", title: "Something new" })).toBe(
      "Something new, for shop",
    );
  });

  it("names a comparison's change in the person's language", () => {
    const intl = createIntl({ locale: "en", messages: { ...catalog, ...screensOwn } });
    const title = (spec: Partial<ComparisonSpec>) =>
      comparisonTitle(intl, { target: "site_01", title: "English", source: "suggestion", ...spec });
    expect(title({ source: "preset", params: { app: "woocommerce", site: "shop" } })).toBe(
      "Apply the WooCommerce preset to shop",
    );
    expect(title({ source: "one-click", rule: "object-cache", params: { site: "shop" } })).toBe(
      "Give shop an object cache",
    );
    expect(
      title({
        source: "autotune",
        rule: "php-workers-saturated",
        params: { from: "4", to: "6", variant: "more", times: "12" },
      }),
    ).toBe("Raise PHP workers from 4 to 6");
    expect(title({ rule: "opcache-off" })).toBe("Turn the OPcache on");
    // What a rule's words need and the comparison lacks keeps the English.
    expect(title({ rule: "php-memory-tight" })).toBe("English");
    expect(title({ source: "manual", title: "Moved the uploads" })).toBe("Moved the uploads");
  });

  it("formats every message it has", () => {
    const all: Record<string, string> = { ...catalog, ...screensOwn, ...errors };
    const intl = createIntl({
      locale: "en",
      messages: all,
      onError: (error) => {
        throw error;
      },
    });
    for (const [id, text] of Object.entries(all)) {
      const values = valuesFor(parse(text, { requiresOtherClause: true }));
      expect(() => intl.formatMessage({ id }, values), id).not.toThrow();
    }
  });
});

describe("a site's performance tab", () => {
  it("shows what the rules suggest, with what it rests on and what to expect", async () => {
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/performance/targets/site_01": () => json(performanceOfShop),
      "GET /api/v1/performance/object-caches": () => json({ items: [] }),
      "GET /api/v1/performance/image-optimizations": () => json({ items: [] }),
      "GET /api/v1/performance/comparisons": () => json({ items: [] }),
    });
    renderPart(TargetTab, { kind: "web.site", resource: site } as ResourceContext, api);
    const card = await screen.findByRole("region", { name: "Raise PHP workers from 4 to 6" });
    expect(card).toHaveTextContent("Times every PHP worker was busy");
    expect(card).toHaveTextContent("48, over the last day");
    expect(card).toHaveTextContent(
      "Up to 2 more requests answered at once, so fewer wait for a worker; each takes about 48 MB more while it runs.",
    );
    expect(card).toHaveTextContent("php.workers: 4 → 6");
    expect(within(card).getByText("High")).toBeInTheDocument();
    const slow = screen.getByRole("region", { name: "Slowest pages" });
    expect(slow).toHaveTextContent("GET /shop");
    expect(slow).toHaveTextContent("2 s");
  });

  it("previews turning on the page cache in one click", async () => {
    let url = "";
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/performance/targets/site_01": () => json(performanceOfShop),
      "GET /api/v1/performance/object-caches": () => json({ items: [] }),
      "GET /api/v1/performance/image-optimizations": () => json({ items: [] }),
      "GET /api/v1/performance/comparisons": () => json({ items: [] }),
      "POST /api/v1/performance/sites/site_01/page-cache": (request) => {
        url = request.url;
        return json(changeSet({ title: "Turn on the page cache of shop" }));
      },
    });
    renderPart(TargetTab, { kind: "web.site", resource: site } as ResourceContext, api);
    const oneClick = await screen.findByRole("region", { name: "In one click" });
    await userEvent.click(within(oneClick).getByRole("button", { name: "Turn on" }));
    await waitFor(() => expect(new URL(url).searchParams.get("dryRun")).toBe("true"));
    expect(await screen.findByRole("dialog")).toHaveTextContent("Turn on the page cache of shop");
  });
});

describe("the performance screens", () => {
  it("apply a suggestion through its preview", async () => {
    let url = "";
    renderShell({
      modules: [performance],
      messages,
      path: "/performance/suggestions?target=site_01",
      api: fakeApi({
        "GET /api/v1/kinds": () => json({ kinds }),
        "GET /api/v1/performance/suggestions": (request) => {
          expect(new URL(request.url).searchParams.get("target")).toBe("site_01");
          return json({ suggestions: [suggestion] });
        },
        "GET /api/v1/performance/targets/site_01": () => json(performanceOfShop),
        "POST /api/v1/performance/suggestions/sug_0011/apply": (request) => {
          url = request.url;
          return json(changeSet({ title: "Raise PHP workers from 4 to 6" }));
        },
      }),
    });
    expect(await screen.findByText("Measured", { exact: false })).toBeInTheDocument();
    const card = await screen.findByRole("region", { name: "Raise PHP workers from 4 to 6" });
    await userEvent.click(within(card).getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(new URL(url).searchParams.get("dryRun")).toBe("true"));
    expect(await screen.findByRole("dialog")).toHaveTextContent("Raise PHP workers from 4 to 6");
  });

  it("show how a change compared, and roll it back", async () => {
    let body: unknown;
    const comparison = resource(
      "perfcmp_01",
      "performance.comparison",
      {
        target: "site_01",
        title: "Raise PHP workers of shop from 4 to 6",
        source: "suggestion",
        rule: "php-workers-saturated",
        changes: [{ path: "php.workers", before: 4, after: 6 }],
        metrics: ["app.time.p95"],
        rollback: "ask",
        windowMinutes: 60,
      },
      {
        phase: "ready",
        started: "2026-10-26T10:00:00Z",
        ends: "2026-10-26T11:00:00Z",
        decided: "2026-10-26T11:00:00Z",
        verdict: "worse",
        waiting: true,
        results: [
          {
            metric: "app.time.p95",
            unit: "ms",
            before: {
              from: "2026-10-26T09:00:00Z",
              to: "2026-10-26T10:00:00Z",
              value: 800,
              samples: 12,
            },
            after: {
              from: "2026-10-26T10:00:00Z",
              to: "2026-10-26T11:00:00Z",
              value: 1200,
              samples: 12,
            },
            changePercent: 50,
            outcome: "worse",
          },
        ],
      },
    );
    renderShell({
      modules: [performance],
      messages,
      path: "/performance/comparisons/perfcmp_01",
      api: fakeApi({
        "GET /api/v1/kinds": () => json({ kinds }),
        "GET /api/v1/performance/comparisons/perfcmp_01": () => json(comparison),
        "GET /api/v1/performance/targets/site_01": () => json(performanceOfShop),
        "POST /api/v1/performance/comparisons/perfcmp_01/actions/roll_back": async (request) => {
          body = await request.json();
          return json(changeSet({ title: "Roll back: Raise PHP workers of shop from 4 to 6" }));
        },
      }),
    });
    expect(await screen.findByText("It measured worse than before")).toBeInTheDocument();
    const row = screen.getByRole("cell", { name: "95th percentile response time" }).closest("tr");
    if (!row) {
      throw new Error("no result is listed");
    }
    expect(row).toHaveTextContent("800 ms");
    expect(row).toHaveTextContent("1.2 s");
    expect(row).toHaveTextContent("+50%");
    expect(row).toHaveTextContent("Worse");
    expect(screen.getByRole("button", { name: "Keep" })).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Roll back" }));
    await waitFor(() => expect(body).toEqual({}));
    expect(await screen.findByRole("dialog")).toHaveTextContent("Roll back: Raise PHP workers");
  });

  it("title a comparison that isn't here as missing", async () => {
    renderShell({
      modules: [performance],
      messages,
      path: "/performance/comparisons/perfcmp_09",
      api: fakeApi({ "GET /api/v1/kinds": () => json({ kinds }) }),
    });
    expect(
      await screen.findByRole("heading", { level: 1, name: "This comparison isn't here" }),
    ).toBeInTheDocument();
  });

  it("title a capacity test that isn't here as missing", async () => {
    renderShell({
      modules: [performance],
      messages,
      path: "/performance/capacity/perfload_09",
      api: fakeApi({ "GET /api/v1/kinds": () => json({ kinds }) }),
    });
    expect(
      await screen.findByRole("heading", { level: 1, name: "This capacity test isn't here" }),
    ).toBeInTheDocument();
  });

  it("add a capacity test only within the module's bounds", async () => {
    let body: { id?: string; spec?: unknown; scope?: unknown } | undefined;
    renderShell({
      modules: [performance],
      messages,
      path: "/performance/capacity?new=1",
      api: fakeApi({
        "GET /api/v1/kinds": () => json({ kinds }),
        "GET /api/v1/web/sites": () => json({ items: [site] }),
        "GET /api/v1/performance/capacity-tests": () => json({ items: [] }),
        "POST /api/v1/performance/capacity-tests": async (request) => {
          body = await request.json();
          return json(changeSet({ title: "Add a capacity test of shop" }));
        },
      }),
    });
    const most = await screen.findByRole("spinbutton", { name: "Most requests at once" });
    await userEvent.clear(most);
    await userEvent.type(most, "900");
    expect(await screen.findByText("A whole number from 1 to 500")).toBeInTheDocument();
    const add = screen.getByRole("button", { name: "Add the test" });
    expect(add).toBeDisabled();
    await userEvent.clear(most);
    await userEvent.type(most, "100");
    await userEvent.click(add);
    await waitFor(() => expect(body?.spec).toBeDefined());
    expect(body?.id).toMatch(/^perfload_/);
    expect(body?.scope).toEqual(account);
    expect(body?.spec).toEqual({
      site: "site_01",
      maxConcurrency: 100,
      steps: 5,
      stepSeconds: 15,
      latencyMs: 1000,
      errorPercent: 2,
    });
  });

  it("apply an app preset to a site from the module's catalog", async () => {
    let body: unknown;
    renderShell({
      modules: [performance],
      messages,
      path: "/performance/presets",
      api: fakeApi({
        "GET /api/v1/kinds": () => json({ kinds }),
        "GET /api/v1/web/sites": () => json({ items: [site] }),
        "GET /api/v1/performance/presets": () => json({ items: [] }),
        "GET /api/v1/performance/app-presets": (request) => {
          expect(new URL(request.url).searchParams.get("account")).toBe("acct_01");
          return json({
            presets: [
              {
                id: "wordpress",
                name: "WordPress",
                version: "1.0.0",
                summary: "Measured settings for WordPress.",
                app: "wordpress",
                php: { workers: 6, memoryLimitMB: 256, opcacheMB: 192 },
                pageCache: { enabled: true, ttlSeconds: 600 },
              },
            ],
          });
        },
        "POST /api/v1/catalog/install": async (request) => {
          body = await request.json();
          return json(changeSet({ title: "Apply the WordPress preset to shop" }));
        },
      }),
    });
    const card = await screen.findByRole("region", { name: "WordPress" });
    expect(card).toHaveTextContent("On, keeping pages for 10 min");
    await userEvent.click(within(card).getByRole("combobox", { name: "Site" }));
    await userEvent.click(await screen.findByRole("option", { name: "shop" }));
    await userEvent.click(within(card).getByRole("button", { name: "Apply" }));
    await waitFor(() =>
      expect(body).toEqual({
        module: "performance",
        item: "wordpress",
        scope: account,
        inputs: { site: "site_01" },
      }),
    );
  });
});

describe("the performance home card", () => {
  it("counts the suggestions and the changes that wait for a decision", async () => {
    const waiting = resource(
      "perfcmp_02",
      "performance.comparison",
      { target: "site_01", title: "Turn on the page cache of shop", source: "one-click" },
      { verdict: "worse", waiting: true },
    );
    renderPart(
      PerformanceCard,
      {},
      fakeApi({
        "GET /api/v1/performance/suggestions": () => json({ suggestions: [suggestion] }),
        "GET /api/v1/performance/comparisons": () => json({ items: [waiting] }),
      }),
    );
    expect(await screen.findByText("1 suggestion")).toBeInTheDocument();
    expect(screen.getByText("1 worth doing soon")).toBeInTheDocument();
    expect(await screen.findByText("1 change measured worse")).toBeInTheDocument();
  });
});
