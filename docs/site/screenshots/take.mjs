// Takes the screenshots of the panel the documentation site and the README
// show, from a racksail dev started fresh for them:
//
//   bin/racksail dev --fresh --data .dev-docs
//   npm --prefix docs/site run screenshots
//   npm --prefix docs/site run screenshots -- command-bar home-dark
//
// It takes every screenshot, or only those it is given the names of.
// RACKSAIL_DOCS_PANEL is the panel's address, http://127.0.0.1:7070 unless
// set. The script gives the simulated server something to show first,
// through the API as the developer racksail dev signs everyone in as: a
// customer's account with a site, a DNS zone and mail. Then it opens each
// screen in Chromium, with the Playwright the end-to-end suites pin
// (npm --prefix test/e2e ci, and npm --prefix test/e2e run browsers once),
// so the site installs nothing for it, and writes it to
// src/assets/screenshots/, in the light theme unless its name says dark.
import { mkdir } from "node:fs/promises";
import { createRequire } from "node:module";
import { fileURLToPath } from "node:url";

/** Loads Playwright from the end-to-end suites' packages. */
function playwright() {
  const require = createRequire(new URL("../../../test/e2e/package.json", import.meta.url));
  try {
    return require("@playwright/test");
  } catch (err) {
    throw new Error("the screenshots use the end-to-end suites' Playwright: run npm --prefix test/e2e ci first", {
      cause: err,
    });
  }
}

const { chromium } = playwright();
const panel = (process.env.RACKSAIL_DOCS_PANEL ?? "http://127.0.0.1:7070").replace(/\/$/, "");
const out = fileURLToPath(new URL("../src/assets/screenshots/", import.meta.url));
const domain = "northwind.example";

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

/** What an earlier run made, when the panel has it: the site's and the zone's IDs. */
async function seeded() {
  const { items: accounts = [] } = await api("GET", "/api/v1/core/accounts?limit=100");
  const account = accounts.find((a) => a.spec?.slug === "northwind");
  if (!account) {
    if (accounts.length > 0) {
      throw new Error("the panel has accounts of its own; start racksail dev with --fresh for the screenshots");
    }
    return undefined;
  }
  const { items: sites = [] } = await api("GET", "/api/v1/web/sites?limit=100");
  const { items: zones = [] } = await api("GET", "/api/v1/dns/zones?limit=100");
  const site = sites.find((s) => s.spec?.name === "shop");
  const zone = zones.find((z) => z.spec?.name === domain);
  return site && zone ? { site: site.id, zone: zone.id } : undefined;
}

/** Gives the simulated server a customer with a site, a zone and mail, and returns where they are. */
async function seed() {
  const earlier = await seeded();
  if (earlier) return earlier;
  // Monitoring stays off: its checks run from the panel over the real
  // network, to names only the simulated server has, and the home screen
  // would fill with alerts that what they check is down.
  for (const id of ["web", "dns", "mail", "databases", "backups"]) {
    await applied(await api("POST", `/api/v1/modules/${id}/actions/turn_on`, {}));
  }
  const account = newID("acct");
  const scope = { level: "account", id: account };
  await applied(
    await api("POST", "/api/v1/core/accounts", {
      id: account,
      spec: { slug: "northwind", name: "Northwind Coffee" },
      scope,
    }),
  );
  const zone = newID("zone");
  await applied(await api("POST", "/api/v1/dns/zones", { id: zone, spec: { name: domain }, scope }));
  const site = newID("site");
  await applied(
    await api("POST", "/api/v1/web/sites", {
      id: site,
      spec: { name: "shop", domains: [{ name: domain }, { name: `www.${domain}` }] },
      scope,
    }),
  );
  await applied(await api("POST", "/api/v1/mail/domains", { spec: { name: domain }, scope }));
  for (const [address, name] of [
    [`hello@${domain}`, "Hello"],
    [`orders@${domain}`, "Orders"],
  ]) {
    await applied(await api("POST", "/api/v1/mail/mailboxes", { spec: { address, name }, scope }));
  }
  // Let the jobs the changes started finish, so screens show them done.
  await until("the jobs to finish", async () => {
    const { jobs } = await api("GET", "/api/v1/jobs?limit=100");
    return !(jobs ?? []).some((job) => job.state === "queued" || job.state === "running");
  });
  return { site, zone };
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
  await page.waitForFunction(() => !document.querySelector('[aria-busy="true"]'), undefined, { polling: 250 });
  await page.evaluate(() => document.fonts.ready);
  await page.waitForTimeout(1500);
}

/** Writes what the page shows to src/assets/screenshots/<name>.png, and closes it. */
async function shoot(page, name) {
  await page.screenshot({ path: `${out}${name}.png`, animations: "disabled" });
  await page.close();
  console.log(`src/assets/screenshots/${name}.png`);
}

/** A change's preview, before anything is applied: a new zone's. */
async function changePreview(context) {
  const page = await open(context, "/dns/zones/new");
  const dialog = page.getByRole("dialog", { name: "Add a zone" });
  await dialog.getByRole("textbox", { name: /Domain/ }).fill(`docs.${domain}`);
  await dialog.getByRole("button", { name: "Preview the change" }).click();
  await page.getByRole("dialog", { name: `Add the zone docs.${domain}` }).waitFor();
  await settle(page);
  return page;
}

/** The command bar over the home screen, finding what the customer has by its name. */
async function commandBar(context) {
  const page = await open(context, "/");
  await page.keyboard.press("ControlOrMeta+k");
  const bar = page.getByRole("dialog", { name: "Command bar" });
  await bar.getByRole("combobox").fill("northwind");
  await bar.getByRole("group", { name: "Resources" }).getByRole("option").first().waitFor();
  await settle(page);
  return page;
}

// Each screenshot by its name, opened in the light appearance unless its
// name says dark, with what seed made.
const shots = {
  home: (context) => open(context, "/"),
  site: (context, made) => open(context, `/web/sites/${made.site}`),
  "dns-zone": (context, made) => open(context, `/dns/zones/${made.zone}`),
  mailboxes: (context) => open(context, "/mail/mailboxes"),
  modules: (context) => open(context, "/settings/modules"),
  changes: (context) => open(context, "/changes"),
  "command-bar": commandBar,
  "change-preview": changePreview,
  "home-dark": (context) => open(context, "/"),
};
const names = process.argv.slice(2);
for (const name of names) {
  if (!Object.hasOwn(shots, name)) {
    throw new Error(`there is no screenshot called ${name}; there are ${Object.keys(shots).join(", ")}`);
  }
}

const made = await seed();
await mkdir(out, { recursive: true });
const browser = await chromium.launch();
try {
  const options = { viewport: { width: 1440, height: 900 }, locale: "en-US", timezoneId: "UTC" };
  const light = await browser.newContext({ ...options, colorScheme: "light" });
  const dark = await browser.newContext({ ...options, colorScheme: "dark" });
  for (const [name, take] of Object.entries(shots)) {
    if (names.length === 0 || names.includes(name)) {
      await shoot(await take(name.endsWith("-dark") ? dark : light, made), name);
    }
  }
} finally {
  await browser.close();
}
