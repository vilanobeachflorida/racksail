import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import type { Kind, Resource } from "@/app/screens/resources/kinds";
import { shellMessages } from "@/lib/i18n";
import { fakeApi, fakeLive, json, renderShell } from "@/test/render";
import { changeSet } from "@/test/resources";
import monitoring from "./index";
import catalog from "./messages/en.json";
import { alignChart } from "./parts";

const messages = { ...shellMessages, ...catalog };

function kind(
  name: string,
  module: string,
  plural: string,
  title: string,
  titleField: string,
): Kind {
  return {
    name,
    module,
    title,
    plural,
    description: `${title}s for tests.`,
    prefix: plural.slice(0, 4),
    scope: name === "web.site" || name === "monitoring.site_analytics" ? "account" : "server",
    path: `/api/v1/${module}/${plural}`,
    risks: { create: "low", update: "low", delete: "medium" },
    actions:
      name === "monitoring.check"
        ? [
            {
              name: "run",
              title: "Run now",
              summary: "Run a check now",
              risk: "read",
              hasInput: false,
            },
          ]
        : [],
    indexes: [],
    events: [],
    backup: { covered: true },
    ui: { titleField },
    spec: { type: "object", properties: {} },
    status: { type: "object", properties: {} },
    inputs: {},
    outputs: {},
  } as unknown as Kind;
}

const kinds = [
  kind("monitoring.check", "monitoring", "checks", "Check", "name"),
  kind("monitoring.alert_rule", "monitoring", "alert-rules", "Alert rule", "name"),
  kind("monitoring.site_analytics", "monitoring", "site-analytics", "Site analytics", "site"),
  kind("monitoring.settings", "monitoring", "settings", "Monitoring settings", ""),
  kind("web.site", "web", "sites", "Site", "name"),
  kind("core.account", "core", "accounts", "Account", "name"),
];

function resource(
  id: string,
  kindName: string,
  spec: unknown,
  status: unknown,
  scope = { level: "server" },
): Resource {
  return {
    id,
    kind: kindName,
    scope,
    generation: 1,
    revision: 4,
    createdAt: "2026-10-01T10:00:00Z",
    updatedAt: "2026-10-18T10:00:00Z",
    spec,
    status,
  } as Resource;
}

const acct = { level: "account", id: "acct_1" };
const site = resource(
  "site_1",
  "web.site",
  { name: "shop", domains: [{ name: "shop.example.com" }] },
  { phase: "ready" },
  acct,
);
const check = resource(
  "moncheck_1",
  "monitoring.check",
  { name: "Checkout", type: "http", target: "https://shop.example.com/checkout" },
  {
    state: "down",
    lastError: "the page answered 502",
    lastRun: "2026-10-26T09:59:00Z",
    uptime: { day: 97.5 },
  },
);
const rule = resource(
  "monalert_1",
  "monitoring.alert_rule",
  {
    name: "Disk almost full",
    condition: { type: "metric", metric: "system.fs.percent", target: "/", threshold: 90 },
    severity: "error",
  },
  { firing: true, since: "2026-10-26T09:30:00Z", detail: "system.fs.percent of / is 93.0%." },
);

const overview = {
  running: true,
  collected: "2026-10-26T10:00:00Z",
  system: {
    cpu: 23.5,
    load: 0.4,
    memoryUsed: 2147483648,
    memoryPercent: 50,
    swap: 0,
    cpus: 4,
    memoryTotal: 4294967296,
    uptime: 86400,
    filesystems: [{ mount: "/", used: 93e9, size: 100e9, percent: 93 }],
  },
  services: 3,
  servicesDown: 1,
  checks: 1,
  checksDown: 1,
  alertsFiring: 1,
  warnings: 1,
  securityUpdates: 2,
  vulnerabilities: 1,
  top: [
    {
      key: "site_1",
      name: "shop.example.com",
      resource: "site_1",
      kind: "web.site",
      scope: acct,
      cpu: 12,
      memory: 268435456,
    },
  ],
};

const services = [
  {
    key: "unit:racksail-panel.service",
    name: "Racksail panel",
    module: "core",
    scope: { level: "server" },
    state: "ok",
    units: [{ name: "racksail-panel.service", activeState: "active", subState: "running" }],
    checks: [],
  },
  {
    key: "site_1",
    name: "shop.example.com",
    module: "web",
    resource: "site_1",
    kind: "web.site",
    scope: acct,
    state: "down",
    units: [
      {
        name: "racksail-site-shop.service",
        activeState: "failed",
        subState: "failed",
        restarts: 5,
      },
    ],
    checks: [
      {
        name: "answers",
        type: "http",
        target: "https://shop.example.com/",
        state: "down",
        error: "connection refused",
      },
    ],
    dependsOn: ["db_1"],
  },
];

const warnings = [
  {
    id: "disk_full:/",
    kind: "disk_full",
    target: "/",
    scope: { level: "server" },
    severity: "warning",
    title: "/ fills up in about 3 days",
    message: "It grows by 2.0 GB a day and is 93% full.",
    forecast: { fullAt: "2026-10-29T12:00:00Z", days: 3.1, perDay: 2147483648, confidence: 0.92 },
    since: "2026-10-26T08:00:00Z",
    updated: "2026-10-26T10:00:00Z",
  },
];

const alerts = {
  firing: [
    {
      rule: "monalert_1",
      name: "Disk almost full",
      scope: { level: "server" },
      severity: "error",
      since: "2026-10-26T09:30:00Z",
      detail: "system.fs.percent of / is 93.0%.",
    },
  ],
  history: [
    {
      id: 1,
      rule: "monalert_1",
      scope: { level: "server" },
      severity: "error",
      fired: "2026-10-26T09:30:00Z",
      detail: "system.fs.percent of / is 93.0%.",
    },
  ],
};

const chart = {
  from: "2026-10-25T10:00:00Z",
  to: "2026-10-26T10:00:00Z",
  resolution: 60,
  step: 300,
  series: [
    {
      name: "system.cpu",
      unit: "percent",
      points: [
        { t: 1000, avg: 10, min: 5, max: 20 },
        { t: 2000, avg: 30, min: 20, max: 40 },
      ],
    },
    {
      name: "system.memory.percent",
      unit: "percent",
      points: [{ t: 2000, avg: 50, min: 50, max: 50 }],
    },
  ],
};

type Route = (request: Request) => Response | Promise<Response>;

function api(extra: Record<string, Route> = {}) {
  return fakeApi({
    "GET /api/v1/kinds": () => json({ kinds }),
    "GET /api/v1/monitoring/overview": () => json(overview),
    "GET /api/v1/monitoring/services": () => json({ services }),
    "GET /api/v1/monitoring/warnings": () => json({ warnings }),
    "GET /api/v1/monitoring/alerts": () => json(alerts),
    "GET /api/v1/monitoring/query": () => json(chart),
    "GET /api/v1/events": () => json({ events: [] }),
    "GET /api/v1/monitoring/checks": () => json({ items: [check] }),
    "GET /api/v1/monitoring/alert-rules": () => json({ items: [rule] }),
    "GET /api/v1/core/accounts": () =>
      json({
        items: [resource("acct_1", "core.account", { name: "Acme", slug: "acme" }, {}, acct)],
      }),
    "GET /api/v1/web/sites": () => json({ items: [site] }),
    "GET /api/v1/web/sites/site_1": () => json(site),
    "GET /api/v1/web/sites/site_1/history": () => json({ versions: [] }),
    "GET /api/v1/changesets": () => json({ changeSets: [] }),
    "GET /api/v1/jobs": () => json({ jobs: [] }),
    "GET /api/v1/operations": () => json({ operations: [] }),
    ...extra,
  });
}

describe("the monitoring screens", () => {
  it("put what needs attention first on the overview", async () => {
    renderShell({ modules: [monitoring], messages, path: "/monitoring", api: api() });
    expect(await screen.findByText("Alert: Disk almost full")).toBeInTheDocument();
    expect(screen.getByText("shop.example.com is down")).toBeInTheDocument();
    expect(screen.getByText("/ fills up in about 3 days")).toBeInTheDocument();
    // The firing alert and the service that is down come before the warning.
    const titles = screen.getAllByRole("alert").map((a) => a.textContent ?? "");
    expect(titles.findIndex((t) => t.includes("Disk almost full"))).toBeLessThan(
      titles.findIndex((t) => t.includes("fills up")),
    );
    expect(screen.getByText("23.5%")).toBeInTheDocument();
    expect(
      screen.getByText(
        "2 security updates are waiting, and 1 vulnerability is known in the runtimes sites use.",
      ),
    ).toBeInTheDocument();
  });

  it("list what runs, and run a check through a preview", async () => {
    let url = "";
    const user = userEvent.setup();
    renderShell({
      modules: [monitoring],
      messages,
      path: "/monitoring/services",
      api: api({
        "POST /api/v1/monitoring/checks/moncheck_1/actions/run": (request) => {
          url = request.url;
          return json(changeSet({ id: "chg_run", title: "Run Checkout", risk: "read" }));
        },
      }),
    });
    const row = (await screen.findByText("racksail-site-shop.service")).closest(
      "tr",
    ) as HTMLElement;
    // The service is down, and so is its health check.
    expect(within(row).getAllByText("Down")).toHaveLength(2);
    expect(within(row).getByText("restarted 5 times")).toBeInTheDocument();
    expect(within(row).getByText("connection refused")).toBeInTheDocument();
    const checkRow = (await screen.findByRole("link", { name: "Checkout" })).closest(
      "tr",
    ) as HTMLElement;
    expect(within(checkRow).getByText("the page answered 502")).toBeInTheDocument();
    expect(within(checkRow).getByText("97.5%")).toBeInTheDocument();
    await user.click(within(checkRow).getByRole("button", { name: "Run now" }));
    await waitFor(() => expect(new URL(url).searchParams.get("dryRun")).toBe("true"));
  });

  it("show only the services with problems when asked", async () => {
    const user = userEvent.setup();
    renderShell({ modules: [monitoring], messages, path: "/monitoring/services", api: api() });
    await screen.findByText("racksail-site-shop.service");
    expect(screen.getByText("Racksail panel")).toBeInTheDocument();
    await user.click(screen.getByRole("switch", { name: "Only those with problems" }));
    expect(screen.queryByText("Racksail panel")).not.toBeInTheDocument();
    expect(screen.getByText("racksail-site-shop.service")).toBeInTheDocument();
  });

  it("search the server's journal and follow it", async () => {
    let query: URLSearchParams | null = null;
    const user = userEvent.setup();
    const { live, sources } = fakeLive();
    renderShell({
      modules: [monitoring],
      messages,
      path: "/monitoring/logs",
      live,
      api: api({
        "GET /api/v1/monitoring/logs": (request) => {
          query = new URL(request.url).searchParams;
          return json({
            lines: [
              {
                time: "2026-10-26T09:58:00Z",
                unit: "ssh.service",
                identifier: "sshd",
                level: "info",
                message: "Accepted publickey for ann",
                cursor: "c2",
              },
              {
                time: "2026-10-26T09:57:00Z",
                unit: "ssh.service",
                identifier: "sshd",
                level: "warning",
                message: "Invalid user admin from 203.0.113.9",
                cursor: "c1",
              },
            ],
            cursor: "c1",
          });
        },
      }),
    });
    await user.type(await screen.findByRole("textbox", { name: /Units/ }), "ssh.service");
    await user.click(screen.getByRole("button", { name: "Search" }));
    expect(await screen.findByText("Invalid user admin from 203.0.113.9")).toBeInTheDocument();
    expect(query?.get("unit")).toBe("ssh.service");
    expect(query?.get("newest")).toBe("true");
    expect(query?.has("account")).toBe(false);
    await user.click(screen.getByRole("switch", { name: "Follow new lines" }));
    const source = await waitFor(() => {
      const s = sources.find((x) => x.url.startsWith("/api/v1/monitoring/logs/stream"));
      expect(s).toBeDefined();
      return s;
    });
    expect(source?.url).toContain("unit=ssh.service");
    source?.open();
    source?.emit(
      "line",
      {
        time: "2026-10-26T09:59:00Z",
        unit: "ssh.service",
        identifier: "sshd",
        level: "error",
        message: "error: kex_exchange_identification",
        cursor: "c3",
      },
      "c3",
    );
    expect(await screen.findByText("error: kex_exchange_identification")).toBeInTheDocument();
  });

  it("show the alerts that fire, early warnings with their forecasts, and the rules", async () => {
    renderShell({ modules: [monitoring], messages, path: "/monitoring/alerts", api: api() });
    expect(await screen.findByText("Firing now")).toBeInTheDocument();
    expect(screen.getAllByText("system.fs.percent of / is 93.0%.").length).toBeGreaterThan(0);
    expect(screen.getByText(/as the trend fits 92%/)).toBeInTheDocument();
    const rules = screen.getByRole("table", { name: "Alert rules" });
    expect(within(rules).getByRole("link", { name: "Disk almost full" })).toHaveAttribute(
      "href",
      "/monitoring/alert-rules/monalert_1",
    );
    expect(within(rules).getByText("A metric's threshold")).toBeInTheDocument();
    const history = screen.getByRole("table", { name: "When alerts fired" });
    expect(within(history).getByText("Still firing")).toBeInTheDocument();
  });

  it("list the updates waiting and look again when asked", async () => {
    let checked = false;
    const user = userEvent.setup();
    renderShell({
      modules: [monitoring],
      messages,
      path: "/monitoring/security",
      api: api({
        "GET /api/v1/monitoring/security": () =>
          json({
            events: [
              {
                time: "2026-10-26T09:00:00Z",
                kind: "ssh",
                severity: "notice",
                message: "Failed password for root from 203.0.113.9",
                source: "203.0.113.9",
              },
            ],
            updates: [
              {
                name: "openssl",
                installed: "3.5.1-1",
                candidate: "3.5.1-1+deb13u1",
                security: true,
                origin: "Debian-Security",
                seen: "2026-10-25T00:00:00Z",
              },
            ],
            updatesChecked: "2026-10-26T06:00:00Z",
            vulnerabilities: [
              {
                id: "CVE-2026-1234",
                runtime: "php/8.4",
                package: "php",
                ecosystem: "Bitnami",
                version: "8.4.10",
                summary: "A heap overflow",
                severity: "HIGH",
                fixed: "8.4.11",
                seen: "2026-10-26T00:00:00Z",
              },
            ],
            runtimes: [
              { ref: "php/8.4", name: "php", version: "8.4.10" },
              { ref: "node/22", name: "node", reason: "it isn't installed yet" },
            ],
          }),
        "POST /api/v1/monitoring/security/check": () => {
          checked = true;
          return json({ updates: 1, securityUpdates: 1, vulnerabilities: 1 }, 202);
        },
      }),
    });
    expect(await screen.findByText("openssl")).toBeInTheDocument();
    expect(screen.getByText("1 security update is waiting")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "CVE-2026-1234" })).toHaveAttribute(
      "href",
      "https://osv.dev/vulnerability/CVE-2026-1234",
    );
    expect(screen.getByText("node/22: it isn't installed yet")).toBeInTheDocument();
    expect(screen.getByText("Failed password for root from 203.0.113.9")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Check now" }));
    expect(
      await screen.findByText("1 update is waiting, 1 for security, and 1 vulnerability is known."),
    ).toBeInTheDocument();
    expect(checked).toBe(true);
  });
});

describe("the settings", () => {
  const settingsKind = {
    ...kinds.find((k) => k.name === "monitoring.settings"),
    spec: {
      type: "object",
      additionalProperties: false,
      properties: {
        logs: {
          type: "object",
          additionalProperties: false,
          description: "How much and how long the journals and access logs keep",
          properties: {
            accessDays: {
              type: "integer",
              minimum: 0,
              maximum: 3650,
              description: "How many days of access logs are kept",
            },
          },
        },
      },
    },
    ui: { hidden: true, groups: [{ name: "Logs", fields: ["logs"] }], fields: {} },
  };

  it("create the settings through a preview the first time they are saved", async () => {
    let body: unknown;
    let url = "";
    const user = userEvent.setup();
    renderShell({
      modules: [monitoring],
      messages,
      path: "/settings/monitoring/settings",
      api: api({
        "GET /api/v1/kinds": () =>
          json({ kinds: kinds.map((k) => (k.name === "monitoring.settings" ? settingsKind : k)) }),
        "GET /api/v1/kinds/monitoring.settings": () => json(settingsKind),
        "GET /api/v1/monitoring/settings": () => json({ items: [] }),
        "POST /api/v1/monitoring/settings": async (request) => {
          url = request.url;
          body = await request.json();
          return json(
            changeSet({ id: "chg_settings", title: "Create monitoring settings", risk: "low" }),
          );
        },
      }),
    });
    const days = await screen.findByRole("spinbutton", { name: /Days of access logs/ });
    await user.type(days, "90");
    await user.click(screen.getByRole("button", { name: "Review the change" }));
    await waitFor(() =>
      expect(body).toEqual({ spec: { logs: { accessDays: 90 } }, scope: { level: "server" } }),
    );
    expect(new URL(url).searchParams.get("dryRun")).toBe("true");
  });
});

describe("the tabs on sites", () => {
  const report = {
    site: "site_1",
    counting: false,
    from: "2026-10-19T10:00:00Z",
    to: "2026-10-26T10:00:00Z",
    step: "day",
    totals: {
      visitors: 0,
      pageviews: 0,
      requests: 1200,
      bytes: 5e7,
      bots: 300,
      botBytes: 1e7,
      s2xx: 1100,
      s3xx: 40,
      s4xx: 50,
      s5xx: 10,
      avgMs: 82.4,
      p50Ms: 40,
      p95Ms: 310,
    },
    series: [
      {
        t: 1761000000000,
        visitors: 0,
        pageviews: 0,
        requests: 1200,
        bytes: 5e7,
        bots: 300,
        errors: 10,
        avgMs: 82.4,
      },
    ],
    pages: [],
    referrers: [],
    countries: [],
    devices: [],
    browsers: [],
    systems: [],
    statuses: [{ key: "200", hits: 1100, visitors: 0 }],
  };

  it("turn on visitor analytics for a site through a preview", async () => {
    let body: unknown;
    const user = userEvent.setup();
    renderShell({
      modules: [monitoring],
      messages,
      path: "/web/sites/site_1",
      api: api({
        "GET /api/v1/monitoring/sites/site_1/analytics": () => json(report),
        "POST /api/v1/monitoring/site-analytics": async (request) => {
          body = await request.json();
          return json(changeSet({ id: "chg_on", title: "Turn on visitor analytics", risk: "low" }));
        },
      }),
    });
    await user.click(await screen.findByRole("tab", { name: "Analytics" }));
    expect(await screen.findByText("Visitors aren't counted for this site")).toBeInTheDocument();
    expect(screen.getByText("1,200")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Turn on visitor analytics" }));
    await waitFor(() => expect(body).toEqual({ spec: { site: "site_1" }, scope: acct }));
  });

  it("change what the edge does with AI crawlers through a preview", async () => {
    let body: unknown;
    let url = "";
    const user = userEvent.setup();
    renderShell({
      modules: [monitoring],
      messages,
      path: "/web/sites/site_1",
      api: api({
        "GET /api/v1/monitoring/sites/site_1/bots": () =>
          json({
            site: "site_1",
            from: "2026-10-19T10:00:00Z",
            to: "2026-10-26T10:00:00Z",
            classes: [
              { class: "human", requests: 900, bytes: 4e7, share: 75 },
              { class: "search", requests: 100, bytes: 5e6, share: 8.3 },
              { class: "ai", requests: 150, bytes: 4e6, share: 12.5 },
              { class: "other", requests: 50, bytes: 1e6, share: 4.1 },
            ],
            bots: [{ class: "ai", name: "GPTBot", requests: 150, bytes: 4e6, share: 12.5 }],
            series: [],
            rules: {},
            robots: {},
            revision: 4,
          }),
        "POST /api/v1/monitoring/sites/site_1/bots": async (request) => {
          url = request.url;
          body = await request.json();
          return json(
            changeSet({
              id: "chg_bots",
              title: "Change what the edge does with bots on shop",
              risk: "low",
            }),
          );
        },
      }),
    });
    await user.click(await screen.findByRole("tab", { name: "Bots" }));
    expect(await screen.findByText("GPTBot")).toBeInTheDocument();
    expect(screen.getByText("12.5%")).toBeInTheDocument();
    await user.click(screen.getByRole("combobox", { name: /AI crawlers/ }));
    await user.click(await screen.findByRole("option", { name: "Block them" }));
    await user.click(screen.getByRole("button", { name: "Review the change" }));
    await waitFor(() =>
      expect(body).toEqual({
        rules: { search: "allow", ai: "block", other: "allow" },
        revision: 4,
      }),
    );
    expect(new URL(url).searchParams.get("dryRun")).toBe("true");
  });
});

describe("charts", () => {
  it("put series on the times they share", () => {
    const aligned = alignChart(chart as never);
    expect(aligned.times).toEqual([1000, 2000]);
    expect(aligned.series[0]?.values).toEqual([10, 30]);
    expect(aligned.series[1]?.values).toEqual([null, 50]);
  });
});
