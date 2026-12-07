import { type APIRequestContext, expect, type Locator, type Page } from "@playwright/test";

/*
 * What the journeys do over and over: apply a change's preview, wait for
 * what a change started, and turn modules on for the journeys that start
 * from them rather than from the setup wizard.
 */

/** The dialog that previews a change, by its title or by its Apply button. */
export function preview(page: Page, title?: string | RegExp): Locator {
  const apply = page.getByRole("button", { name: "Apply", exact: true });
  return title
    ? page.getByRole("dialog").filter({ hasText: title }).filter({ has: apply })
    : page.getByRole("dialog").filter({ has: apply });
}

/**
 * Applies the change preview on screen, answering the confirmation a risky
 * change asks for, with the name to type when it removes data.
 */
export async function applyPreview(page: Page, title?: string | RegExp): Promise<void> {
  const dialog = preview(page, title).last();
  await expect(dialog).toBeVisible();
  const apply = dialog.getByRole("button", { name: "Apply", exact: true });
  // The button says when applying asks to confirm first, by the dialog it opens.
  const asks = (await apply.getAttribute("aria-haspopup")) === "dialog";
  await apply.click();
  if (asks) {
    // The confirmation asks the change's title as a question, and its last
    // button repeats it.
    const confirm = page.getByRole("alertdialog");
    await expect(confirm).toBeVisible();
    const typed = confirm.locator("label code");
    if ((await typed.count()) > 0) {
      await confirm.getByRole("textbox").fill((await typed.first().innerText()).trim());
    }
    await confirm.getByRole("button").last().click();
  }
  await expect(dialog).toBeHidden({ timeout: 60_000 });
}

/** Chooses an option of a select, by the option's name. */
export async function choose(page: Page, select: Locator, option: string | RegExp): Promise<void> {
  await select.click();
  await page.getByRole("option", { name: option }).first().click();
}

/** A toast that says it. */
export function toast(page: Page, text: string | RegExp): Locator {
  return page.locator("[data-sonner-toast]").filter({ hasText: text });
}

/** A module's state as the panel reports it: off, on, active, stopping or removing. */
export async function moduleState(request: APIRequestContext, id: string): Promise<string> {
  const answer = await request.get(`/api/v1/modules/${id}`);
  expect(answer.ok(), await answer.text()).toBe(true);
  return ((await answer.json()) as { state?: string }).state ?? "";
}

/** Whether a module is visible: on, or active because something uses it. */
export async function moduleOn(request: APIRequestContext, id: string): Promise<boolean> {
  const state = await moduleState(request, id);
  return state === "on" || state === "active";
}

/**
 * Turns modules on through the API, with what they need, as the modules'
 * switches do, for journeys about what comes after; the setup and modules
 * journeys turn them on in the panel. They are all asked for before any is
 * on: one that needs a module still turning on waits for it.
 */
export async function turnOn(request: APIRequestContext, ...ids: string[]): Promise<void> {
  for (const id of ids) {
    if (await moduleOn(request, id)) {
      continue;
    }
    const answer = await request.post(`/api/v1/modules/${id}/actions/turn_on`, { data: {} });
    // A module asked for before may have turned it on, as one it needs, meanwhile.
    if (answer.status() === 409 && (await moduleOn(request, id))) {
      continue;
    }
    expect(answer.ok(), await answer.text()).toBe(true);
  }
  for (const id of ids) {
    await expect.poll(() => moduleOn(request, id), { timeout: 60_000, message: `${id} turns on` }).toBe(true);
  }
}

/** Opens a hosting account with an owner of its own, and returns its ID once it is there. */
export async function openAccount(request: APIRequestContext, slug: string, name: string): Promise<string> {
  const answer = await request.post("/api/v1/core/accounts/open", {
    data: { slug, name, owner: { username: slug, name: `${name} owner` } },
  });
  expect(answer.ok(), await answer.text()).toBe(true);
  const { changeSet } = (await answer.json()) as { changeSet: { changes: { kind: string; id: string }[] } };
  const id = changeSet.changes.find((c) => c.kind === "core.account")?.id ?? "";
  expect(id, "the account's ID").not.toBe("");
  await expect.poll(async () => (await request.get(`/api/v1/core/accounts/${id}`)).ok(), { timeout: 60_000 }).toBe(true);
  return id;
}

/**
 * Has this server's DNS serve a zone for an account, so the account's
 * sites and mail domains under it get their records, and their domains are
 * verified, without anyone pointing anything anywhere.
 */
export async function accountZone(request: APIRequestContext, account: string, name: string): Promise<void> {
  const answer = await request.post("/api/v1/dns/zones", { data: { scope: { level: "account", id: account }, spec: { name } } });
  expect(answer.ok(), await answer.text()).toBe(true);
  await expect
    .poll(
      async () => {
        const zones = (await (await request.get("/api/v1/dns/zones")).json()) as { items?: { spec: { name: string }; status?: { phase?: string } }[] };
        return zones.items?.find((z) => z.spec.name === name)?.status?.phase ?? "";
      },
      { timeout: 60_000, message: `the zone ${name} is served` },
    )
    .toBe("ready");
}

/** How far along a resource is, as an answer of the API says. */
async function phase(request: APIRequestContext, path: string): Promise<string> {
  const answer = await request.get(path);
  return answer.ok() ? (((await answer.json()) as { status?: { phase?: string } }).status?.phase ?? "") : "";
}

/**
 * Makes a resource through the API, for journeys that need one their own
 * journey makes in the panel, and returns its ID once it reaches a phase:
 * ready, unless it waits for something more, as a site from Git waits for
 * its first deploy.
 */
export async function make(request: APIRequestContext, path: string, kind: string, body: object, reached = "ready"): Promise<string> {
  const answer = await request.post(path, { data: body });
  expect(answer.ok(), await answer.text()).toBe(true);
  const { changes } = (await answer.json()) as { changes: { kind: string; id: string }[] };
  const id = changes.find((c) => c.kind === kind)?.id ?? "";
  expect(id, `the ${kind}'s ID`).not.toBe("");
  await expect.poll(() => phase(request, `${path}/${id}`), { timeout: 120_000, message: `${id} is ${reached}` }).toBe(reached);
  return id;
}

/** The ID at the end of the address on screen, such as a resource's after its page opened. */
export function lastSegment(page: Page): string {
  return new URL(page.url()).pathname.split("/").filter(Boolean).at(-1) ?? "";
}

/** A name of this run's own, for things a journey makes. */
export function unique(label: string): string {
  return `${label}-${Date.now().toString(36)}`;
}
