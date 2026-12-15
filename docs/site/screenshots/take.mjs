// Takes the screenshots of the panel the documentation site and the README
// show, from a racksail dev started fresh for them, and the picture GitHub
// and link previews show:
//
//   bin/racksail dev --fresh --data .dev-docs
//   npm --prefix docs/site run screenshots
//   npm --prefix docs/site run screenshots -- command-bar home-dark
//
// It takes every one, or only those it is given the names of, such as
// social for the picture.
// RACKSAIL_DOCS_PANEL is the panel's address, http://127.0.0.1:7070 unless
// set. The script gives the simulated server something to show first,
// through the API as the developer racksail dev signs everyone in as:
// three customers' accounts, each with its DNS zone, sites deployed from
// racksail dev's demo repository, mail and databases, and a nightly backup
// of it all that has run once. What an earlier run made is kept. Then it
// opens each screen in Chromium, with the Playwright the end-to-end suites
// pin (npm --prefix test/e2e ci, and npm --prefix test/e2e run browsers
// once), so the site installs nothing for it, and writes it to
// src/assets/screenshots/, in the light theme unless its name says dark.
// The picture for link previews goes to public/social.png, which the site
// serves as it is.
import { mkdir, readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { fileURLToPath } from "node:url";

/** Loads Playwright from the end-to-end suites' packages. */
function playwright() {
  const require = createRequire(new URL("../../../test/e2e/package.json", import.meta.url));
  try {
    return require("@playwright/test");
  } catch (err) {
    throw new Error(
      "the screenshots use the end-to-end suites' Playwright: run npm --prefix test/e2e ci first",
      {
        cause: err,
      },
    );
  }
}

const { chromium } = playwright();
const panel = (process.env.RACKSAIL_DOCS_PANEL ?? "http://127.0.0.1:7070").replace(/\/$/, "");
const out = fileURLToPath(new URL("../src/assets/screenshots/", import.meta.url));
const server = { level: "server" };

// racksail dev's demo repository, a static site every simulated server can
// fetch, which each customer's sites deploy.
const repository = "https://git.example.com/demo/site.git";

// The customers the simulated server hosts, under names kept for examples.
// A site with a database gets one of its own, on the server of the engine
// it names. Sites serve static files or PHP, which serve the demo
// repository as it is: a Node.js or Python site would need an app of its
// own to answer, and monitoring would find it down.
const customers = [
  {
    slug: "northwind",
    name: "Northwind Coffee",
    domain: "northwind.example",
    sites: [
      {
        name: "shop",
        domains: ["northwind.example", "www.northwind.example"],
        stack: "php",
        database: ["northwind_shop", "mariadb"],
      },
      { name: "blog", domains: ["blog.northwind.example"] },
      { name: "wholesale", domains: ["wholesale.northwind.example"], stack: "php" },
    ],
    mailboxes: [
      ["hello", "Hello"],
      ["orders", "Orders"],
      ["wholesale", "Wholesale"],
      ["roastery", "Roastery"],
    ],
  },
  {
    slug: "fabrikam",
    name: "Fabrikam Studio",
    domain: "fabrikam.example",
    sites: [
      { name: "www", domains: ["fabrikam.example"] },
      {
        name: "portfolio",
        domains: ["portfolio.fabrikam.example"],
        stack: "php",
        database: ["fabrikam_portfolio", "mariadb"],
      },
      {
        name: "clients",
        domains: ["clients.fabrikam.example"],
        stack: "php",
        database: ["fabrikam_clients", "postgresql"],
      },
    ],
    mailboxes: [
      ["studio", "Studio"],
      ["jobs", "Jobs"],
      ["billing", "Billing"],
    ],
  },
  {
    slug: "contoso",
    name: "Contoso Books",
    domain: "contoso.example",
    sites: [
      {
        name: "store",
        domains: ["contoso.example"],
        stack: "php",
        database: ["contoso_store", "mariadb"],
      },
      { name: "events", domains: ["events.contoso.example"] },
    ],
    mailboxes: [
      ["info", "Info"],
      ["support", "Support"],
    ],
  },
];

/** Calls the panel's API and returns the answer's JSON, failing on an error. */
async function api(method, path, body) {
  const answer = await fetch(panel + path, {
    method,
    headers: { "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await answer.text();
  if (!answer.ok) {
    throw new Error(`${method} ${path} answered ${answer.status}: ${text}`);
  }
  return text ? JSON.parse(text) : undefined;
}

/** Waits until check returns something, asking every half second. */
async function until(what, check, seconds = 300) {
  const end = Date.now() + seconds * 1000;
  for (;;) {
    const result = await check();
    if (result) return result;
    if (Date.now() > end) throw new Error(`gave up waiting for ${what}`);
    await new Promise((resolve) => setTimeout(resolve, 500));
  }
}

/** Waits for a change set to be carried out, and returns it. */
async function applied(changeSet) {
  return until(changeSet.title, async () => {
    const now = await api("GET", `/api/v1/changesets/${changeSet.id}`);
    if (now.state === "failed" || now.state === "undone") {
      throw new Error(`${changeSet.title} ${now.state}: ${JSON.stringify(now.error ?? {})}`);
    }
    return now.state === "applied" && now;
  });
}

/**
 * Returns the ID of the resource path lists whose spec match picks, after
 * making it from body when there is none yet.
 */
async function ensure(path, kind, match, body) {
  const { items = [] } = await api("GET", `${path}?limit=100`);
  const there = items.find((item) => match(item.spec ?? {}));
  if (there) return there.id;
  const changeSet = await api("POST", path, body);
  await applied(changeSet);
  const id = changeSet.changes?.find((c) => c.kind === kind)?.id;
  if (!id) throw new Error(`${changeSet.title} made no ${kind}`);
  return id;
}

/** Turns the modules on that aren't on yet. */
async function turnOn(...ids) {
  const { modules } = await api("GET", "/api/v1/modules");
  for (const id of ids) {
    if (!modules.find((m) => m.manifest.id === id)?.enabled) {
      await applied(await api("POST", `/api/v1/modules/${id}/actions/turn_on`, {}));
    }
  }
}

/** Deploys a site from its repository, unless it is live already. */
async function deploy(site) {
  const release = async () => (await api("GET", `/api/v1/web/sites/${site}`)).status?.release;
  if (await release()) return;
  await applied(await api("POST", `/api/v1/web/sites/${site}/actions/deploy`, {}));
  await until(`${site} to be deployed`, release);
}

/** An ID of the panel's form, chosen up front: the kind's prefix and a ULID. */
function newID(prefix) {
  const alphabet = "0123456789abcdefghjkmnpqrstvwxyz";
  let time = Date.now();
  let id = "";
  for (let i = 0; i < 10; i++) {
    id = alphabet[time % 32] + id;
    time = Math.floor(time / 32);
  }
  for (let i = 0; i < 16; i++) id += alphabet[Math.floor(Math.random() * 32)];
  return `${prefix}_${id}`;
}

/**
 * Makes a customer's account, zone, databases, sites and mail, and returns
 * the zone's and the first site's IDs.
 */
async function customer(c, servers) {
  // An account is in its own scope, so its ID is chosen before it is made.
  const id = newID("acct");
  const account = await ensure("/api/v1/core/accounts", "core.account", (s) => s.slug === c.slug, {
    id,
    spec: { slug: c.slug, name: c.name },
    scope: { level: "account", id },
  });
  const scope = { level: "account", id: account };
  const zone = await ensure("/api/v1/dns/zones", "dns.zone", (s) => s.name === c.domain, {
    spec: { name: c.domain },
    scope,
  });
  const sites = [];
  for (const s of c.sites) {
    const spec = {
      name: s.name,
      domains: s.domains.map((name) => ({ name })),
      stack: s.stack ?? "static",
      source: { type: "git", git: { url: repository, branch: "main" } },
      // Sites that run code stay up, as busy ones would, rather than
      // sleeping until their next visit.
      alwaysOn: s.stack !== undefined,
    };
    if (s.database) {
      const [name, engine] = s.database;
      spec.database = await ensure(
        "/api/v1/databases/databases",
        "databases.database",
        (d) => d.name === name,
        {
          spec: { name, server: servers[engine] },
          scope,
        },
      );
    }
    const site = await ensure(
      "/api/v1/web/sites",
      "web.site",
      (x) => x.name === s.name && x.domains?.[0]?.name === s.domains[0],
      {
        spec,
        scope,
      },
    );
    await deploy(site);
    sites.push(site);
  }
  await ensure("/api/v1/mail/domains", "mail.domain", (s) => s.name === c.domain, {
    spec: { name: c.domain },
    scope,
  });
  for (const [user, name] of c.mailboxes) {
    const address = `${user}@${c.domain}`;
    await ensure("/api/v1/mail/mailboxes", "mail.mailbox", (s) => s.address === address, {
      spec: { address, name, quotaMB: 2048 },
      scope,
    });
  }
  return { zone, site: sites[0] };
}

/**
 * Makes the backup key, a destination on the server's own disk and a
 * nightly policy, runs the policy once and checks the destination after it.
 */
async function backups() {
  if (!(await api("GET", "/api/v1/backups/key")).exists) {
    const shown = await api("POST", "/api/v1/backups/key/ceremony", {});
    await applied(
      await api("POST", `/api/v1/backups/key/ceremony/${shown.ceremony}/confirm`, {
        key: shown.key,
      }),
    );
  }
  const destination = await ensure(
    "/api/v1/backups/destinations",
    "backups.destination",
    (s) => s.name === "local-disk",
    {
      spec: { name: "local-disk", type: "local", local: {}, description: "This server's own disk" },
      scope: server,
    },
  );
  const policy = await ensure(
    "/api/v1/backups/policies",
    "backups.policy",
    (s) => s.name === "nightly",
    {
      spec: {
        name: "nightly",
        target: { server: true, allAccounts: true },
        frequency: "daily",
        keep: { daily: 7, weekly: 4, monthly: 6 },
        destinations: [destination],
        description: "The server and every account, every night",
      },
      scope: server,
    },
  );
  const lastWorked = async () =>
    (await api("GET", `/api/v1/backups/policies/${policy}`)).status?.lastSuccess;
  if (!(await lastWorked())) {
    await applied(await api("POST", `/api/v1/backups/policies/${policy}/actions/run`, {}));
    await until("the first backup", lastWorked);
    await applied(
      await api("POST", `/api/v1/backups/destinations/${destination}/actions/check`, {}),
    );
  }
}

/**
 * Gives the simulated server its customers and backups, and returns where
 * the first customer's zone and site are.
 */
async function seed() {
  const { items: accounts = [] } = await api("GET", "/api/v1/core/accounts?limit=100");
  const ours = new Set(customers.map((c) => c.slug));
  if (accounts.some((a) => !ours.has(a.spec?.slug))) {
    throw new Error(
      "the panel has accounts of its own; start racksail dev with --fresh for the screenshots",
    );
  }
  // A server in use has been set up, so home shows what it holds instead
  // of the setup wizard's card.
  await api("PUT", "/api/v1/setup", { finished: true });
  await turnOn("monitoring", "web", "dns", "mail", "databases", "backups", "marketplace");
  // The simulated runtimes report the versions they first shipped with,
  // which osv.dev knows dozens of vulnerabilities in, and what it knows
  // changes from day to day. The lookups stay off, so home shows the
  // customers' activity and every run looks the same.
  const settings = await until("the monitoring settings", async () => {
    const { items = [] } = await api("GET", "/api/v1/monitoring/settings");
    return items[0];
  });
  if (!settings.spec.security?.noVulnerabilities) {
    const security = { ...settings.spec.security, noVulnerabilities: true };
    await applied(
      await api("PUT", `/api/v1/monitoring/settings/${settings.id}`, {
        spec: { ...settings.spec, security },
        revision: settings.revision,
      }),
    );
  }
  const servers = {};
  for (const [name, engine] of [
    ["main", "mariadb"],
    ["postgres", "postgresql"],
  ]) {
    servers[engine] = await ensure(
      "/api/v1/databases/servers",
      "databases.server",
      (s) => s.name === name,
      {
        spec: { name, engine, default: true },
        scope: server,
      },
    );
  }
  const made = [];
  for (const c of customers) {
    made.push(await customer(c, servers));
  }
  await backups();
  // Let the jobs the changes started finish, so screens show them done.
  await until("the jobs to finish", async () => {
    const { jobs } = await api("GET", "/api/v1/jobs?limit=100");
    return !(jobs ?? []).some((job) => job.state === "queued" || job.state === "running");
  });
  return made[0];
}

/**
 * Opens a screen in a page of its own and waits until it shows what it
 * loaded: its heading, no table or button still busy, and the fonts. The
 * panel keeps streams open for live updates, so the network never goes
 * quiet.
 */
async function open(context, path) {
  const page = await context.newPage();
  await page.goto(panel + path, { waitUntil: "domcontentloaded" });
  await page.locator("main h1").first().waitFor();
  await settle(page);
  return page;
}

/** Waits until nothing on the page is busy and its fonts are in. */
async function settle(page) {
  await page.waitForFunction(() => !document.querySelector('[aria-busy="true"]'), undefined, {
    polling: 250,
  });
  await page.evaluate(() => document.fonts.ready);
  await page.waitForTimeout(1500);
}

/** Writes what the page shows to src/assets/screenshots/<name>.png, and closes it. */
async function shoot(page, name) {
  await page.screenshot({ path: `${out}${name}.png`, animations: "disabled" });
  await page.close();
  console.log(`src/assets/screenshots/${name}.png`);
}

/**
 * A site's screen, once it shows what the site uses: its CPU takes two
 * readings, a few seconds apart.
 */
async function siteOverview(context, made) {
  const page = await open(context, `/web/sites/${made.site}`);
  const cpu = page.getByRole("main").getByText("Of one CPU", { exact: true }).locator("..");
  await until("the site's CPU", async () => !(await cpu.innerText()).startsWith("\u2014"), 60);
  await settle(page);
  return page;
}

/** A change's preview, before anything is applied: a new zone's. */
async function changePreview(context, made) {
  const page = await open(context, "/dns/zones/new");
  const dialog = page.getByRole("dialog", { name: "Add a zone" });
  await dialog.getByRole("textbox", { name: /Domain/ }).fill(`docs.${made.domain}`);
  await dialog.getByRole("button", { name: "Preview the change" }).click();
  await page.getByRole("dialog", { name: `Add the zone docs.${made.domain}` }).waitFor();
  await settle(page);
  return page;
}

/** The command bar over the home screen, finding what the customer has by its name. */
async function commandBar(context, made) {
  const page = await open(context, "/");
  await page.keyboard.press("ControlOrMeta+k");
  const bar = page.getByRole("dialog", { name: "Command bar" });
  await bar.getByRole("combobox").fill(made.slug);
  await bar.getByRole("group", { name: "Resources" }).getByRole("option").first().waitFor();
  await settle(page);
  return page;
}

/** How many minutes of the server's CPU monitoring has recorded in the last hour. */
async function minutesRecorded() {
  const to = new Date();
  const from = new Date(to.getTime() - 3600 * 1000);
  const query = new URLSearchParams({
    name: "system.cpu",
    from: from.toISOString(),
    to: to.toISOString(),
  });
  const { series = [] } = await api("GET", `/api/v1/monitoring/query?${query}`);
  return series[0]?.points?.length ?? 0;
}

/**
 * Monitoring's overview over the last hour, once its charts have a few
 * minutes to draw: monitoring reads the server once a minute from when the
 * seed turned it on.
 */
async function monitoringOverview(context) {
  await until(
    "monitoring to record a few minutes",
    async () => (await minutesRecorded()) >= 6,
    600,
  );
  const page = await open(context, "/monitoring");
  const range = page.getByRole("combobox", { name: "Time range" });
  await range.click();
  await page.getByRole("option", { name: "Last hour" }).click();
  await range.blur();
  await settle(page);
  return page;
}

/** The marketplace, showing the apps its catalogs offer. */
async function catalogApps(context) {
  const page = await open(context, "/marketplace");
  await page.getByRole("main").getByRole("button", { name: "Apps", exact: true }).click();
  await settle(page);
  return page;
}

// Each screenshot by its name, opened in the light appearance unless its
// name says dark, with what seed made. Monitoring comes last, so its charts
// have the most minutes to show.
const shots = {
  home: (context) => open(context, "/"),
  sites: (context) => open(context, "/web/sites"),
  site: siteOverview,
  "dns-zone": (context, made) => open(context, `/dns/zones/${made.zone}`),
  mailboxes: (context) => open(context, "/mail/mailboxes"),
  apps: catalogApps,
  backups: (context) => open(context, "/backups"),
  modules: (context) => open(context, "/settings/modules"),
  changes: (context) => open(context, "/changes"),
  "command-bar": commandBar,
  "change-preview": changePreview,
  "home-dark": (context) => open(context, "/"),
  monitoring: monitoringOverview,
};

/** The file a picture for the site comes from, as a data: URL. */
async function dataURL(path, type) {
  const bytes = await readFile(new URL(path, import.meta.url));
  return `data:${type};base64,${bytes.toString("base64")}`;
}

/**
 * The picture GitHub and link previews show, 1280 by 640: the logo, the
 * tagline and what Racksail is beside the home screen, in the panel's dark
 * palette.
 */
async function social(dark) {
  const home = await open(dark, "/");
  const shot = await home.screenshot({ animations: "disabled" });
  const screen = `data:image/png;base64,${shot.toString("base64")}`;
  await home.close();
  const logo = await dataURL(
    "../../../brand/logo/racksail-logo-horizontal-dark.svg",
    "image/svg+xml",
  );
  const inter = await dataURL(
    "../node_modules/@fontsource-variable/inter/files/inter-latin-wght-normal.woff2",
    "font/woff2",
  );
  const page = await dark.newPage();
  await page.setViewportSize({ width: 1280, height: 640 });
  await page.setContent(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<style>
  @font-face { font-family: Inter; font-weight: 100 900; src: url(${inter}) format("woff2"); }
  html, body { margin: 0; width: 1280px; height: 640px; overflow: hidden; }
  body {
    position: relative;
    font-family: Inter, sans-serif;
    color: #e6edf5;
    background: radial-gradient(circle at 20% 15%, #0f2036, #0a1626 55%, #06101c);
  }
  .words {
    position: absolute; left: 72px; top: 0; bottom: 0; width: 470px;
    display: flex; flex-direction: column; justify-content: center;
  }
  .words img { width: 272px; margin-bottom: 52px; }
  h1 { margin: 0; font-size: 64px; line-height: 1.08; font-weight: 700; letter-spacing: -0.02em; }
  p { margin: 28px 0 0; font-size: 26px; line-height: 1.4; color: #9fb0c4; }
  .screen {
    position: absolute; left: 600px; top: 96px; width: 900px;
    border: 1px solid #22344c; border-radius: 14px; box-shadow: 0 24px 64px #00000080;
  }
</style>
</head>
<body>
  <div class="words">
    <img src="${logo}" alt="Racksail">
    <h1>Your server, your rules.</h1>
    <p>Free and open source server platform for Debian 13</p>
  </div>
  <img class="screen" src="${screen}" alt="">
</body>
</html>`);
  await page.evaluate(() => document.fonts.ready);
  return page;
}

// Pictures made from the panel for elsewhere than the pages, by name, and
// where each is written.
const pictures = {
  social: { take: social, path: "../public/social.png" },
};

const names = process.argv.slice(2);
for (const name of names) {
  if (!Object.hasOwn(shots, name) && !Object.hasOwn(pictures, name)) {
    const all = [...Object.keys(shots), ...Object.keys(pictures)];
    throw new Error(`there is no screenshot called ${name}; there are ${all.join(", ")}`);
  }
}

const first = await seed();
const made = { ...first, slug: customers[0].slug, domain: customers[0].domain };
await mkdir(out, { recursive: true });
const browser = await chromium.launch();
try {
  const options = { viewport: { width: 1440, height: 900 }, locale: "en-US", timezoneId: "UTC" };
  const light = await browser.newContext({ ...options, colorScheme: "light" });
  const dark = await browser.newContext({ ...options, colorScheme: "dark" });
  for (const [name, picture] of Object.entries(pictures)) {
    if (names.length === 0 || names.includes(name)) {
      const page = await picture.take(dark);
      const path = fileURLToPath(new URL(picture.path, import.meta.url));
      await page.screenshot({ path, animations: "disabled" });
      await page.close();
      console.log(path);
    }
  }
  for (const [name, take] of Object.entries(shots)) {
    if (names.length === 0 || names.includes(name)) {
      await shoot(await take(name.endsWith("-dark") ? dark : light, made), name);
    }
  }
} finally {
  await browser.close();
}
