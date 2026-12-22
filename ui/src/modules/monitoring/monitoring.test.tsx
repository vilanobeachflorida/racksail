import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createIntl } from "react-intl";
import { describe, expect, it } from "vitest";
import type { Kind, Resource } from "@/app/screens/resources/kinds";
import { createFormatters } from "@/lib/format";
import { shellMessages } from "@/lib/i18n";
import { emptyPanelKinds } from "@/test/empty-panel";
import { fakeApi, fakeLive, json, renderShell } from "@/test/render";
import { changeSet } from "@/test/resources";
import type { SeriesInfo, Warning } from "./api";
import monitoring from "./index";
import catalogEntry from "./messages/en.json";
import catalogRest from "./messages/rest/en.json";
import { checkTarget, metricGroups, partTargets, seriesLabel } from "./metrics";
import { alignChart } from "./parts";
import { resourceTargets } from "./resource-metrics";
import { metricKinds } from "./rest";
import screenCatalog from "./screens/messages/en.json";
import { alertReasonText, botName, checkProblemText, warningText } from "./texts";

const catalog = { ...catalogEntry, ...catalogRest };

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

const acct = { level: "account", id: "acct_1" } as const;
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
    lastProblem: "status",
    lastDetail: "502",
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
        problem: "refused",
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
    name: "/",
    severity: "warning",
    title: "/ fills up in about 3 days",
    message: "It grows by 2.0 GB a day and is 93% full.",
    values: { percent: 93, used: 93e9, capacity: 100e9 },
    forecast: { fullAt: "2026-10-29T10:00:00Z", days: 3, perDay: 2147483648, confidence: 0.92 },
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
      detail: "system.fs.percent of / is 93.0%, above the threshold of 90.0%.",
      reason: {
        code: "above",
        metric: "system.fs.percent",
        target: "/",
        unit: "percent",
        threshold: 90,
      },
      value: 93,
    },
  ],
  history: [
    {
      id: 1,
      rule: "monalert_1",
      scope: { level: "server" },
      severity: "error",
      fired: "2026-10-26T09:30:00Z",
      detail: "Down: Checkout.",
      reason: { code: "checks_down", names: ["Checkout"], count: 1 },
      value: 1,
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

const recorded = "2026-10-26T10:00:00Z";
const server = { level: "server" } as const;

/** The series a server with a disk, a site and a check keeps. */
const allSeries: SeriesInfo[] = [
  {
    name: "check.latency",
    target: "moncheck_1",
    resource: "moncheck_1",
    scope: server,
    last: recorded,
  },
  { name: "check.up", target: "moncheck_1", resource: "moncheck_1", scope: server, last: recorded },
  {
    name: "check.up",
    target: "svc:site_1:answers",
    resource: "site_1",
    scope: acct,
    last: recorded,
  },
  { name: "edge.requests", target: "site_1", resource: "site_1", scope: acct, last: recorded },
  {
    name: "racksail_web_php_workers",
    target: "site_1",
    resource: "site_1",
    labels: { pool: "shop" },
    scope: acct,
    last: recorded,
  },
  { name: "resource.cpu", target: "site_1", resource: "site_1", scope: acct, last: recorded },
  { name: "resource.io.read", target: "site_1", resource: "site_1", scope: acct, last: recorded },
  { name: "resource.io.write", target: "site_1", resource: "site_1", scope: acct, last: recorded },
  { name: "system.cpu", scope: server, last: recorded },
  { name: "system.disk.read", target: "sda", scope: server, last: recorded },
  { name: "system.disk.write", target: "sda", scope: server, last: recorded },
  { name: "system.fs.percent", target: "/", scope: server, last: recorded },
  { name: "system.net.rx", target: "eth0", scope: server, last: recorded },
];

/** Answers a list of series as the panel filters it. */
function seriesAnswer(request: Request): Response {
  const q = new URL(request.url).searchParams;
  const prefix = q.get("prefix") ?? "";
  const target = q.get("target");
  const owner = q.get("resource");
  return json({
    series: allSeries.filter(
      (s) =>
        s.name.startsWith(prefix) &&
        (target === null || (s.target ?? "") === target) &&
        (owner === null || s.resource === owner),
    ),
  });
}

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
    expect(within(row).getByText("The connection was refused")).toBeInTheDocument();
    const checkRow = (await screen.findByRole("link", { name: "Checkout" })).closest(
      "tr",
    ) as HTMLElement;
    expect(within(checkRow).getByText("The page answered 502")).toBeInTheDocument();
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
    let query = new URLSearchParams();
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
    expect(query.get("unit")).toBe("ssh.service");
    expect(query.get("newest")).toBe("true");
    expect(query.has("account")).toBe(false);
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
    expect(
      screen.getByText("system.fs.percent of / is 93%, above the threshold of 90%."),
    ).toBeInTheDocument();
    expect(screen.getByText(/as the trend fits 92%/)).toBeInTheDocument();
    const rules = screen.getByRole("table", { name: "Alert rules" });
    expect(within(rules).getByRole("link", { name: "Disk almost full" })).toHaveAttribute(
      "href",
      "/monitoring/alert-rules/monalert_1",
    );
    expect(within(rules).getByText("A metric's threshold")).toBeInTheDocument();
    const history = screen.getByRole("table", { name: "When alerts fired" });
    expect(within(history).getByText("Still firing")).toBeInTheDocument();
    expect(within(history).getByText("A check is down: Checkout.")).toBeInTheDocument();
    expect(screen.getByText("/ fills up in about 3 days")).toBeInTheDocument();
  });

  it("link a warning of kernel errors to the memory test, and dismiss it", async () => {
    let dismissed = false;
    const user = userEvent.setup();
    const kernelWarning = {
      id: "kernel_error",
      kind: "kernel_error",
      scope: server,
      severity: "error",
      title: "The kernel reported 2 errors that can mean failing hardware",
      message: "Part of the kernel crashed twice.",
      since: "2026-10-26T08:00:00Z",
      updated: "2026-10-26T10:00:00Z",
      values: { errors: 2, oopses: 2, lockups: 0, hardware: 0, corrected: 0 },
      kernel: {
        first: "2026-10-26T02:14:00Z",
        latest: "2026-10-26T07:32:00Z",
        line: "BUG: unable to handle page fault for address: ffff9e2b4c2d1000",
      },
    };
    renderShell({
      modules: [monitoring],
      messages,
      path: "/monitoring/alerts",
      api: api({
        "GET /api/v1/monitoring/warnings": () =>
          json({
            warnings: [
              dismissed
                ? {
                    ...kernelWarning,
                    cleared: "2026-10-26T10:05:00Z",
                    dismissed: "2026-10-26T10:05:00Z",
                  }
                : kernelWarning,
            ],
          }),
        "POST /api/v1/monitoring/warnings/kernel_error/dismiss": () => {
          dismissed = true;
          return json({
            ...kernelWarning,
            cleared: "2026-10-26T10:05:00Z",
            dismissed: "2026-10-26T10:05:00Z",
          });
        },
      }),
    });
    expect(
      await screen.findByText("The kernel reported 2 errors that can mean failing hardware"),
    ).toBeInTheDocument();
    expect(
      screen.getByText(/^Part of the kernel crashed twice\. The first was on/),
    ).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "How to test the memory" })).toHaveAttribute(
      "href",
      "https://vilanobeachflorida.github.io/racksail/modules/monitoring/#test-the-memory",
    );
    await user.click(screen.getByRole("button", { name: "Dismiss" }));
    expect(await screen.findByText(/^Dismissed /)).toBeInTheDocument();
    expect(dismissed).toBe(true);
    expect(screen.queryByRole("button", { name: "Dismiss" })).not.toBeInTheDocument();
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

  it("say which checks the settings turn off, and offer none when both are", async () => {
    const user = userEvent.setup();
    const report = {
      events: [],
      updates: [],
      updatesChecked: "2026-10-26T06:00:00Z",
      vulnerabilities: [],
      vulnerabilitiesError: "osv.dev answered 503",
      runtimes: [],
      vulnerabilitiesOff: true,
    };
    const view = renderShell({
      modules: [monitoring],
      messages,
      path: "/monitoring/security",
      api: api({
        "GET /api/v1/monitoring/security": () => json(report),
        "POST /api/v1/monitoring/security/check": () =>
          json(
            { updates: 2, securityUpdates: 0, vulnerabilities: 0, vulnerabilitiesOff: true },
            202,
          ),
      }),
    });
    expect(
      await screen.findByText("osv.dev isn't asked: the monitoring settings turn this check off."),
    ).toBeInTheDocument();
    expect(screen.queryByText("osv.dev couldn't be asked last time")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Check now" }));
    expect(
      await screen.findByText(
        "2 updates are waiting, none for security. osv.dev wasn't asked: the monitoring settings turn that check off.",
      ),
    ).toBeInTheDocument();
    view.unmount();

    renderShell({
      modules: [monitoring],
      messages,
      path: "/monitoring/security",
      api: api({
        "GET /api/v1/monitoring/security": () => json({ ...report, updatesOff: true }),
      }),
    });
    expect(
      await screen.findByText("Not looked for: the monitoring settings turn this check off."),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Check now" })).not.toBeInTheDocument();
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
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() =>
      expect(body).toEqual({ spec: { logs: { accessDays: 90 } }, scope: { level: "server" } }),
    );
    expect(new URL(url).searchParams.get("dryRun")).toBe("true");
    // The preview shows what the change does, in the screens' words.
    const dialog = await screen.findByRole("dialog");
    expect(await within(dialog).findByText("Create monitoring settings")).toBeInTheDocument();
    expect(within(dialog).getByText("Low risk")).toBeInTheDocument();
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
    expect(screen.getByText("95 in 100 within 310 ms")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Turn on visitor analytics" }));
    await waitFor(() => expect(body).toEqual({ spec: { site: "site_1" }, scope: acct }));
  });

  it("show how long fast answers take to a tenth of a millisecond", async () => {
    const user = userEvent.setup();
    renderShell({
      modules: [monitoring],
      messages,
      path: "/web/sites/site_1",
      api: api({
        "GET /api/v1/monitoring/sites/site_1/analytics": () =>
          json({ ...report, totals: { ...report.totals, avgMs: 0.2, p50Ms: 0.2, p95Ms: 0.4 } }),
      }),
    });
    await user.click(await screen.findByRole("tab", { name: "Analytics" }));
    expect(await screen.findByText("95 in 100 within 0.4 ms")).toBeInTheDocument();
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
            bots: [
              { class: "ai", name: "GPTBot", requests: 150, bytes: 4e6, share: 12.5 },
              { class: "other", name: "-", requests: 30, bytes: 6e5, share: 2.5 },
            ],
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
    expect(screen.getByText("No user agent")).toBeInTheDocument();
    expect(screen.getByText("12.5%")).toBeInTheDocument();
    await user.click(screen.getByRole("combobox", { name: /AI crawlers/ }));
    await user.click(await screen.findByRole("option", { name: "Block them" }));
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() =>
      expect(body).toEqual({
        rules: { search: "allow", ai: "block", other: "allow" },
        revision: 4,
      }),
    );
    expect(new URL(url).searchParams.get("dryRun")).toBe("true");
  });

  it("chart the server's parts, what runs and the checks on the timeline", async () => {
    const asked: URLSearchParams[] = [];
    const charted = (target: string | null, ...names: string[]) =>
      asked.some((q) => q.get("target") === target && q.getAll("name").join() === names.join());
    const user = userEvent.setup();
    renderShell({
      modules: [monitoring],
      messages,
      path: "/monitoring/timeline",
      api: api({
        "GET /api/v1/monitoring/series": seriesAnswer,
        "GET /api/v1/monitoring/query": (request) => {
          asked.push(new URL(request.url).searchParams);
          return json(chart);
        },
      }),
    });
    await waitFor(() => expect(charted(null, "system.cpu")).toBe(true));
    const pick = async (what: string) => {
      await user.click(screen.getByRole("combobox", { name: "What to chart" }));
      await user.click(await screen.findByRole("option", { name: what }));
    };
    await pick("Disk sda");
    await waitFor(() => expect(charted("sda", "system.disk.read", "system.disk.write")).toBe(true));
    await pick("Filesystem /");
    await waitFor(() => expect(charted("/", "system.fs.percent")).toBe(true));
    await pick("Interface eth0");
    await waitFor(() => expect(charted("eth0", "system.net.rx")).toBe(true));
    // What runs for a site: its own metrics, its requests and a module's.
    await pick("shop.example.com");
    await waitFor(() => expect(charted("site_1", "resource.cpu")).toBe(true));
    await user.click(screen.getByRole("combobox", { name: "Which metrics" }));
    expect(await screen.findByRole("option", { name: "Requests" })).toBeInTheDocument();
    expect(screen.getByRole("option", { name: "Disk reads and writes" })).toBeInTheDocument();
    await user.click(screen.getByRole("option", { name: "racksail_web_php_workers" }));
    await waitFor(() => expect(charted("site_1", "racksail_web_php_workers")).toBe(true));
    // A check people added, by its name, and a service's own.
    await pick("Check Checkout");
    await waitFor(() => expect(charted("moncheck_1", "check.up")).toBe(true));
    await pick("shop.example.com: answers");
    await waitFor(() => expect(charted("svc:site_1:answers", "check.up")).toBe(true));
  });

  it("open the timeline on a service from its row", async () => {
    const asked: URLSearchParams[] = [];
    const user = userEvent.setup();
    renderShell({
      modules: [monitoring],
      messages,
      path: "/monitoring/services",
      api: api({
        "GET /api/v1/monitoring/series": seriesAnswer,
        "GET /api/v1/monitoring/query": (request) => {
          asked.push(new URL(request.url).searchParams);
          return json(chart);
        },
      }),
    });
    await user.click(
      await screen.findByRole("link", { name: "Chart shop.example.com on the timeline" }),
    );
    await waitFor(() =>
      expect(
        asked.some(
          (q) => q.get("target") === "site_1" && q.getAll("name").join() === "resource.cpu",
        ),
      ).toBe(true),
    );
    expect(screen.getByRole("combobox", { name: "What to chart" })).toHaveTextContent(
      "shop.example.com",
    );
  });

  it("chart what runs for a site, its requests and its checks on its Metrics tab", async () => {
    const asked: URLSearchParams[] = [];
    const user = userEvent.setup();
    renderShell({
      modules: [monitoring],
      messages,
      path: "/web/sites/site_1",
      api: api({
        "GET /api/v1/monitoring/series": seriesAnswer,
        "GET /api/v1/monitoring/query": (request) => {
          asked.push(new URL(request.url).searchParams);
          return json(chart);
        },
      }),
    });
    await user.click(await screen.findByRole("tab", { name: "Metrics" }));
    expect(await screen.findByText("Check answers")).toBeInTheDocument();
    const charted = (target: string, ...names: string[]) =>
      asked.some((q) => q.get("target") === target && q.getAll("name").join() === names.join());
    await waitFor(() => {
      expect(charted("site_1", "resource.cpu")).toBe(true);
      expect(charted("site_1", "resource.io.read", "resource.io.write")).toBe(true);
      expect(charted("site_1", "edge.requests")).toBe(true);
      expect(charted("site_1", "racksail_web_php_workers")).toBe(true);
      expect(charted("svc:site_1:answers", "check.up")).toBe(true);
    });
  });

  it("say when nothing is recorded about a resource yet", async () => {
    const user = userEvent.setup();
    renderShell({
      modules: [monitoring],
      messages,
      path: "/web/sites/site_1",
      api: api({ "GET /api/v1/monitoring/series": () => json({ series: [] }) }),
    });
    await user.click(await screen.findByRole("tab", { name: "Metrics" }));
    expect(await screen.findByText("Nothing is recorded about this yet")).toBeInTheDocument();
  });
});

describe("what monitoring found, in the person's words", () => {
  const english = createIntl({ locale: "en", messages: { ...messages, ...screenCatalog } });
  const f = createFormatters(english);
  const warning = (kind: Warning["kind"], values: Record<string, number>, more = {}): Warning => ({
    id: `${kind}:x`,
    kind,
    scope: { level: "server" },
    severity: "warning",
    title: "The server's English title",
    message: "The server's English message.",
    since: "2026-10-26T08:00:00Z",
    updated: "2026-10-26T10:00:00Z",
    values,
    ...more,
  });

  it("say each early warning from its kind and values", () => {
    expect(
      warningText(
        english,
        f,
        warning("disk_full", { percent: 97, used: 97e9, capacity: 100e9 }, { name: "/srv" }),
      ),
    ).toEqual({
      title: "/srv is almost full",
      message: "97% of 93 GiB is in use, 2.8 GiB left.",
    });
    expect(
      warningText(
        english,
        f,
        warning("memory_creep", { from: 2 ** 30, to: 3 * 2 ** 30 }, { name: "shop" }),
      ).title,
    ).toBe("shop keeps taking more memory");
    expect(
      warningText(
        english,
        f,
        warning("restart_loop", { restarts: 1, total: 6 }, { name: "php.service" }),
      ).message,
    ).toMatch(/^systemd restarted it once in the last 15 minutes, 6 times since it started\./);
    expect(
      warningText(english, f, warning("error_spike", { errors: 40, usual: 2.25 }, { name: "shop" }))
        .message,
    ).toMatch(
      /^It answered 40 requests with an error of 500 or more in the last ten minutes, against about 2\.3 usually\./,
    );
    expect(
      warningText(
        english,
        f,
        warning(
          "login_attack",
          { failures: 60, panel: 10, ssh: 50 },
          { sources: ["203.0.113.9", "198.51.100.4"] },
        ),
      ).message,
    ).toMatch(
      /^60 failed sign-ins in the last ten minutes: 10 to the panel and 50 over SSH\. Most came from 203\.0\.113\.9 and 198\.51\.100\.4\./,
    );
    expect(
      warningText(english, f, warning("mail_volume", { messages: 400, usual: 20 })).title,
    ).toBe("The server suddenly sends much more mail");
    const kernel = {
      first: "2026-12-20T02:14:00Z",
      latest: "2026-12-20T11:32:00Z",
      line: "BUG: unable to handle page fault for address: ffff9e2b4c2d1000",
    };
    const oopses = warningText(
      english,
      f,
      warning(
        "kernel_error",
        { errors: 3, oopses: 2, lockups: 0, hardware: 1, corrected: 0 },
        { kernel },
      ),
    );
    expect(oopses.title).toBe("The kernel reported 3 errors that can mean failing hardware");
    expect(oopses.message).toMatch(
      /^Part of the kernel crashed twice\. The processor or the memory reported 1 hardware error\. The first was on .+ and the latest on .+, when the kernel logged “BUG: unable to handle page fault for address: ffff9e2b4c2d1000”\. Failing memory is a common cause/,
    );
    const corrected = warningText(
      english,
      f,
      warning(
        "kernel_error",
        { errors: 1, oopses: 0, lockups: 0, hardware: 1, corrected: 1 },
        { kernel },
      ),
    );
    expect(corrected.title).toBe("The kernel reported an error that can mean failing hardware");
    expect(corrected.message).toMatch(
      /^The processor or the memory corrected 1 error\. It happened on .+, and the kernel logged “/,
    );
    // A warning kept before warnings carried their values reads as the server put it.
    expect(warningText(english, f, warning("memory_creep", {}))).toEqual({
      title: "The server's English title",
      message: "The server's English message.",
    });
  });

  it("say why an alert fires from its reason", () => {
    expect(
      alertReasonText(
        english,
        f,
        { code: "below", metric: "system.memory.available", unit: "bytes", threshold: 5e8 },
        2e8,
        "",
      ),
    ).toBe("system.memory.available is 200 MB, below the threshold of 500 MB.");
    expect(
      alertReasonText(
        english,
        f,
        { code: "services_down", names: ["mail", "shop"], count: 2 },
        2,
        "",
      ),
    ).toBe("2 services are down: mail and shop.");
    expect(
      alertReasonText(english, f, { code: "warnings", names: ["disk_full"], count: 2 }, 2, ""),
    ).toBe("2 early warnings hold: A disk filling up.");
    expect(
      alertReasonText(english, f, { code: "events", count: 3, windowMinutes: 10 }, 3, ""),
    ).toBe("3 matching events in the last 10 min.");
    expect(alertReasonText(english, f, undefined, undefined, "Down: shop.")).toBe("Down: shop.");
  });

  it("say why a check failed from its problem", () => {
    expect(checkProblemText(english, { problem: "status", detail: "302", expect: "200" })).toBe(
      "The page answered 302, not 200",
    );
    expect(checkProblemText(english, { problem: "unit_state", detail: "failed" })).toBe(
      "The unit is failed, not active",
    );
    expect(checkProblemText(english, { problem: "certificate_expiring", certificateDays: 1 })).toBe(
      "The certificate expires in 1 day",
    );
    // What the panel doesn't name is the system's own message.
    expect(
      checkProblemText(english, { problem: "other", error: "read: connection reset by peer" }),
    ).toBe("read: connection reset by peer");
    expect(checkProblemText(english, {})).toBeUndefined();
  });

  it("name the bots it groups", () => {
    expect(botName(english, "Other")).toBe("Other bots");
    expect(botName(english, "-")).toBe("No user agent");
    expect(botName(english, "GPTBot")).toBe("GPTBot");
  });

  it("use a translation when there is one", () => {
    const french = createIntl({
      locale: "fr",
      messages: {
        ...messages,
        ...screenCatalog,
        "monitoring.warning.restartLoop": "{name} redémarre sans cesse",
        "monitoring.problem.timeout": "Pas de réponse à temps",
      },
    });
    const ff = createFormatters(french);
    expect(
      warningText(
        french,
        ff,
        warning("restart_loop", { restarts: 4, total: 9 }, { name: "php.service" }),
      ).title,
    ).toBe("php.service redémarre sans cesse");
    expect(checkProblemText(french, { problem: "timeout", error: "no answer in time" })).toBe(
      "Pas de réponse à temps",
    );
  });
});

describe("charts", () => {
  const english = createIntl({ locale: "en", messages: { ...messages, ...screenCatalog } });

  it("chart each target's metrics by family, then modules' own", () => {
    expect(metricGroups(allSeries, "site_1").map((g) => [g.id, g.names])).toEqual([
      ["resourceCpu", ["resource.cpu"]],
      ["resourceIo", ["resource.io.read", "resource.io.write"]],
      ["requests", ["edge.requests"]],
      ["racksail_web_php_workers", ["racksail_web_php_workers"]],
    ]);
    expect(metricGroups(allSeries, "sda").map((g) => g.names)).toEqual([
      ["system.disk.read", "system.disk.write"],
    ]);
    expect(metricGroups(allSeries, "").map((g) => g.id)).toEqual(["cpu"]);
    expect(partTargets(allSeries)).toEqual({
      disk: ["sda"],
      filesystem: ["/"],
      interface: ["eth0"],
    });
    expect(
      resourceTargets(
        allSeries.filter((s) => s.resource === "site_1"),
        "site_1",
      ),
    ).toEqual(["site_1", "svc:site_1:answers"]);
  });

  it("name a service's own checks and series with their labels", () => {
    expect(checkTarget("svc:unit:racksail-panel.service:panel answers")).toEqual({
      target: "svc:unit:racksail-panel.service:panel answers",
      service: "unit:racksail-panel.service",
      check: "panel answers",
    });
    expect(checkTarget("moncheck_1")).toEqual({ target: "moncheck_1" });
    expect(seriesLabel(english, "system.disk.write")).toBe("Written");
    expect(seriesLabel(english, "racksail_web_php_workers", { pool: "shop", app: "x" })).toBe(
      "racksail_web_php_workers (app=x, pool=shop)",
    );
  });

  it("put the Metrics tab on kinds the panel has", () => {
    for (const name of metricKinds) {
      const module = name.slice(0, name.indexOf("."));
      expect(
        emptyPanelKinds(module).map((k) => k.name),
        name,
      ).toContain(name);
    }
  });

  it("put series on the times they share", () => {
    const aligned = alignChart(chart as never);
    expect(aligned.times).toEqual([1000, 2000]);
    expect(aligned.series[0]?.values).toEqual([10, 30]);
    expect(aligned.series[1]?.values).toEqual([null, 50]);
  });
});
