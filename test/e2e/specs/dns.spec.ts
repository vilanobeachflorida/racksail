import { type APIRequestContext, expect, type Page, test } from "@playwright/test";

// The DNS module's main flows, against a racksail dev of their own at
// RACKSAIL_E2E_MODULES_URL, where suites turn modules on: on the panel the
// other suites share, a module's row in the sidebar and its home card would
// change the screens their visual baselines hold. The simulated server
// serves zones as Knot DNS does, so a zone made here is published and
// signed. Nothing here asks servers outside this one: propagation checks
// wait for a click, which the suite leaves alone.
const panel = process.env.RACKSAIL_E2E_MODULES_URL;

test.skip(!panel, "needs the modules' racksail dev, which playwright.config.ts and local.sh start");
test.describe.configure({ mode: "serial" });
test.use({ baseURL: panel });

/** Turns a module on through the API, as its switch in the settings does, and waits until it runs. */
async function turnOn(request: APIRequestContext, id: string): Promise<void> {
  // Active is on, with something using it.
  const running = async () => {
    const module = (await (await request.get(`/api/v1/modules/${id}`)).json()) as { state?: string };
    return module.state === "on" || module.state === "active";
  };
  if (await running()) {
    return;
  }
  const answer = await request.post(`/api/v1/modules/${id}/actions/turn_on`, { data: {} });
  expect(answer.ok(), await answer.text()).toBe(true);
  await expect.poll(running, { timeout: 60_000 }).toBe(true);
}

/** A domain of this run's own, so runs against a kept panel never meet. */
function domain(label: string): string {
  return `${label}-${Date.now().toString(36)}.example`;
}

/** Applies the change preview that is open, named by its change's title. */
async function apply(page: Page, title: string): Promise<void> {
  const preview = page.getByRole("dialog", { name: title });
  await expect(preview).toBeVisible();
  await preview.getByRole("button", { name: "Apply" }).click();
  await expect(preview).toBeHidden();
}

/** Adds a zone through its dialog and preview, and returns the address of its screen. */
async function addZone(page: Page, name: string): Promise<string> {
  await page.goto("/dns/zones/new");
  const dialog = page.getByRole("dialog", { name: "Add a zone" });
  await dialog.getByRole("textbox", { name: /Domain/ }).fill(name);
  await dialog.getByRole("button", { name: "Preview the change" }).click();
  await apply(page, `Add the zone ${name}`);
  await expect(page.getByRole("heading", { level: 1, name })).toBeVisible();
  return new URL(page.url()).pathname;
}

test.beforeEach(async ({ request }, info) => {
  test.skip(info.project.name !== "desktop", "the zones are the panel's, made once");
  await turnOn(request, "dns");
});

test("adds a zone and edits its records in place, with the linter's word", async ({ page }) => {
  const name = domain("records");
  await addZone(page, name);
  const table = page.getByRole("table", { name: `Records of ${name}` });
  // The default records new zones start with.
  await expect(table.getByText("www", { exact: true })).toBeVisible();

  await page.getByRole("button", { name: "Add a record" }).click();
  await table.getByRole("textbox", { name: "Name" }).first().fill("www");
  await table.getByRole("textbox", { name: "Value" }).first().fill("203.0.113.30");
  await expect(table.getByText("A CNAME can't share www with other records.")).toBeVisible();
  const bar = page.getByRole("region", { name: "Unsaved changes" });
  await expect(bar.getByRole("button", { name: "Preview the change" })).toBeDisabled();

  await table.getByRole("textbox", { name: "Name" }).first().fill("mail");
  await expect(bar.getByRole("button", { name: "Preview the change" })).toBeEnabled();
  await bar.getByRole("button", { name: "Preview the change" }).click();
  await apply(page, `Change the records of ${name}`);
  await expect(table.getByText("203.0.113.30")).toBeVisible();
  await expect(bar).toBeHidden();
});

test("shows a zone's DS record and checks propagation only when asked", async ({ page }) => {
  const name = domain("signed");
  const zone = await addZone(page, name);
  await page.goto(`${zone}/dnssec`);
  await expect(page.getByText("DS records for the registrar")).toBeVisible({ timeout: 20_000 });
  await page.goto(`${zone}/nameservers`);
  await expect(page.getByRole("heading", { level: 1, name })).toBeVisible();
  await page.goto(`${zone}/propagation`);
  await expect(page.getByRole("button", { name: "Check now" })).toBeVisible();
});

test("imports a zone from its file through a preview", async ({ page, request }) => {
  const name = domain("imported");
  await page.goto("/dns/import");
  await page.getByRole("textbox", { name: /Domain/ }).fill(name);
  await page
    .getByRole("textbox", { name: /Zone file/ })
    .fill(`$ORIGIN ${name}.\n$TTL 3600\n@ IN A 203.0.113.10\nwww IN CNAME ${name}.\n`);
  await page.getByRole("button", { name: "Read the records" }).click();
  await expect(page.getByText(`2 records read for ${name}`)).toBeVisible();
  await page.getByRole("button", { name: "Preview importing 2 records" }).click();
  await apply(page, `Import into ${name}`);
  await expect(page.getByRole("heading", { level: 1, name })).toBeVisible();
  const table = page.getByRole("table", { name: `Records of ${name}` });
  await expect(table.getByText("203.0.113.10")).toBeVisible();

  // The preview was applied by its ID; the import is announced once that
  // change set is applied, and once only.
  const announced = async () => {
    const answer = await request.get("/api/v1/events?type=dns.zone.imported&limit=100");
    const body = (await answer.json()) as {
      events: { data?: { zone?: string; source?: string; records?: number } }[] | null;
    };
    return (body.events ?? []).filter((event) => event.data?.zone === name);
  };
  await expect.poll(async () => (await announced()).length, { timeout: 20_000 }).toBe(1);
  expect((await announced())[0]?.data).toMatchObject({ source: "file", records: 2 });
});
