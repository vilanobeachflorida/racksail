import type { APIRequestContext, Page } from "@playwright/test";
import { applyPreview, choose, moduleOn } from "./flows";
import { expect, test } from "./panel";
import { railEntries, railEntry } from "./rail";

// The first boot: the setup wizard a new server opens on, with each
// profile, and every step after the profile with the one that turns on the
// most.

interface Profile {
  id: string;
  name: string;
  modules: string[];
}

async function profiles(request: APIRequestContext): Promise<Profile[]> {
  const answer = await request.get("/api/v1/modules/profiles");
  expect(answer.ok()).toBe(true);
  return ((await answer.json()) as { profiles: Profile[] }).profiles;
}

/**
 * Chooses a profile in the wizard and applies it, as a new server's admin
 * does. A profile whose modules are all on already, as Minimal's are on a
 * new server, has nothing to preview.
 */
async function applyProfile(page: Page, name: string, previewed = true) {
  await page.goto("/welcome");
  await expect(page.getByRole("heading", { level: 1, name: "Set up your server" })).toBeVisible();
  await page.getByRole("radiogroup", { name: "Profiles" }).getByRole("radio", { name: new RegExp(`^${name}`) }).check();
  await page.getByRole("button", { name: "Preview and apply" }).click();
  if (previewed) {
    await applyPreview(page, `Turn on the ${name} profile`);
  }
}

const ids = ["all-in-one", "web-hosting", "home-server", "virtualization-host", "mail-server", "dns-server", "minimal"];

for (const id of ids) {
  test(`applies the ${id} profile from the setup wizard`, async ({ page }) => {
    const profile = (await profiles(page.request)).find((p) => p.id === id);
    expect(profile, `the panel offers ${id}`).toBeDefined();
    if (!profile) {
      return;
    }
    // A new server's network module is always on, and Minimal has no other.
    const nothingToTurnOn = profile.modules.every((m) => m === "network");
    await applyProfile(page, profile.name, !nothingToTurnOn);
    if (nothingToTurnOn) {
      await expect(page.getByRole("dialog")).toHaveCount(0);
    }
    // The wizard goes on to the server's names once the profile's job has
    // turned its modules on, not as soon as the panel took the change.
    await expect(page.getByRole("heading", { level: 2, name: "Names" })).toBeVisible({ timeout: 120_000 });
    await expect(page.getByRole("button", { name: "Profile done" })).toBeVisible();

    for (const module of profile.modules) {
      expect(await moduleOn(page.request, module), `${module} is on`).toBe(true);
    }
    // The rail follows without a reload: what the profile turned on is
    // there, and what it didn't isn't.
    for (const [module] of Object.entries(railEntries)) {
      if (profile.modules.includes(module)) {
        await expect(railEntry(page, module), `the rail offers ${module}`).toBeVisible();
      } else if (!(await moduleOn(page.request, module))) {
        await expect(railEntry(page, module), `the rail leaves ${module} out`).toHaveCount(0);
      }
    }
    // A server for DNS asks for its name servers too.
    const nameServers = page.getByRole("heading", { name: "Name servers" });
    if (profile.modules.includes("dns")) {
      await expect(nameServers).toBeVisible();
    } else {
      await expect(nameServers).toHaveCount(0);
    }
  });
}

test("walks a new server through every step of the setup wizard", async ({ page, hooks }) => {
  await page.goto("/");
  const card = page.getByRole("region", { name: "Finish setting up" });
  await expect(card).toBeVisible();
  await card.getByRole("link", { name: "Start setup" }).click();
  await expect(page).toHaveURL(/\/welcome/);

  await test.step("profile", async () => {
    await applyProfile(page, "All-in-one");
    await expect(page.getByRole("heading", { level: 2, name: "Names" })).toBeVisible({ timeout: 120_000 });
  });

  await test.step("names", async () => {
    // The name servers follow the domain until one is edited.
    await page.getByRole("textbox", { name: "Fully qualified name" }).fill("server1.example.com");
    await expect(page.getByRole("textbox", { name: "Name server 1" })).toHaveValue("ns1.example.com");
    await page.getByRole("textbox", { name: "Name server 2" }).fill("ns2.example.net");
    // The step's one button saves the name, then the name servers, each
    // previewed, and finishes the step after the last.
    await page.getByRole("button", { name: "Preview and save" }).click();
    await applyPreview(page, /(Create|Update) network settings/);
    await applyPreview(page, /(Create|Update) name servers/);
    await expect
      .poll(async () => {
        const settings = await (await page.request.get("/api/v1/network/settings")).json();
        const spec = settings.items?.[0]?.spec ?? {};
        return `${spec.hostname}.${spec.domain}`;
      })
      .toBe("server1.example.com");
    await expect
      .poll(async () => JSON.stringify(await (await page.request.get("/api/v1/dns/nameservers")).json()))
      .toContain("ns2.example.net");
  });

  await test.step("network", async () => {
    await expect(page.getByRole("heading", { level: 2, name: "Network" })).toBeVisible();
    await expect(page.getByText(/The internet (reaches|sees) this server at/)).toBeVisible();
    await page.getByRole("button", { name: "Continue", exact: true }).click();
  });

  await test.step("assistant", async () => {
    await expect(page.getByRole("heading", { level: 2, name: "Assistant" })).toBeVisible();
    await page.getByRole("button", { name: "Preview and turn on the assistant" }).click();
    await applyPreview(page);
    await expect.poll(() => moduleOn(page.request, "ai"), { timeout: 60_000 }).toBe(true);
    // The profile turned the marketplace on, which fetches the official
    // catalog at once, so the step offers the catalog's local models.
    const models = await localModels(page.request);
    if (models.length > 0) {
      const offered = page.getByRole("radiogroup", { name: "Local models" });
      await expect(offered.getByRole("radio")).toHaveCount(models.length);
      for (const name of models) {
        await expect(offered).toContainText(name);
      }
    } else {
      await expect(page.getByText("No catalog that is on offers local models")).toBeVisible();
    }
    // The assistant's own journey connects a provider instead, so the step
    // is left for later.
    await expect(railEntryFor(page, "/ai")).toBeVisible();
    await page.getByRole("button", { name: "Skip this step" }).click();
    await expect(page.getByRole("button", { name: "Assistant skipped" })).toBeVisible();
  });

  await test.step("backups", async () => {
    await expect(page.getByRole("heading", { level: 2, name: "Backups" })).toBeVisible();
    // The key first: backups are encrypted with it before they go anywhere.
    await page.getByRole("button", { name: "Make the backup key" }).click();
    await expect(page.getByText("This is the only time the key is shown")).toBeVisible();
    const key = (await page.locator("code").filter({ hasText: /\w{4,}/ }).first().innerText()).trim();
    expect(key.length).toBeGreaterThan(20);
    await page.getByRole("button", { name: "I saved it" }).click();
    // Dashes, spaces and case don't matter when it's typed back.
    await page.getByRole("textbox", { name: "The key you saved" }).fill(key.toLowerCase());
    await page.getByRole("button", { name: "Preview and keep the key" }).click();
    await applyPreview(page);
    await expect(page.getByText(/The backup key \S+ is kept\./)).toBeVisible({ timeout: 60_000 });

    const destination = page.getByRole("region", { name: "Where backups go" });
    await destination.getByRole("textbox", { name: "Name", exact: true }).fill("local-disk");
    // A disk of this server comes first, and asks for nothing else's settings.
    await expect(destination.getByRole("radio", { name: /^This server/ })).toBeChecked();
    await expect(destination.getByRole("textbox", { name: "Bucket", exact: true })).toHaveCount(0);
    await destination
      .getByRole("textbox", { name: "Folder", exact: true })
      .fill("/srv/racksail/backups/local-disk");
    await destination.getByRole("button", { name: "Preview and add" }).click();
    await applyPreview(page);
    await expect(page.getByText("Backups go to local-disk.")).toBeVisible({ timeout: 60_000 });
    await page.getByRole("button", { name: "Continue", exact: true }).click();
  });

  await test.step("notifications", async () => {
    await expect(page.getByRole("heading", { level: 2, name: "Notifications" })).toBeVisible();
    // Alerts go to a webhook this journey receives, which the test reaches.
    const add = page.getByRole("region", { name: "Add a channel" });
    await add.getByRole("textbox", { name: "Name", exact: true }).fill("admins");
    await choose(page, add.getByRole("combobox", { name: "Type" }), /webhook/i);
    await add.getByRole("textbox", { name: /^(URL|Url|Address)/ }).first().fill(`${hooks.url}/alerts`);
    await add.getByRole("button", { name: /^(Preview|Add)/ }).last().click();
    await applyPreview(page);
    await expect(page.getByText("Alerts go to admins.")).toBeVisible({ timeout: 60_000 });
    await page.getByRole("button", { name: "Send a test to admins" }).click();
    await expect(page.getByText("The test reached admins")).toBeVisible({ timeout: 60_000 });
    expect(hooks.received.map((r) => r.path)).toContain("/alerts");
    await page.getByRole("button", { name: "Continue", exact: true }).click();
  });

  await test.step("get started", async () => {
    await expect(page.getByRole("heading", { level: 2, name: "Get started" })).toBeVisible();
    await expect(page.getByRole("link", { name: /^Create a site/ })).toBeVisible();
    await expect(page.getByRole("link", { name: /^Install an app/ })).toBeVisible();
    await page.getByRole("button", { name: "Finish setup" }).click();
    await expect(page).toHaveURL(/\/$/);
    // The home screen stops asking once every step is done.
    await expect(page.getByRole("region", { name: "Finish setting up" })).toHaveCount(0);
  });
});

function railEntryFor(page: Page, to: string) {
  return page.getByRole("navigation", { name: "Main" }).locator(`a[href="${to}"]`).first();
}

/** A catalog as the panel lists it, as far as the journey reads one. */
interface Catalog {
  spec: { name: string };
  status?: { syncedAt?: string; syncError?: string };
}

/**
 * The names of the local models the catalogs offer once the official
 * catalog's first fetch is over. racksail dev fetches it from where it is
 * published, so a panel that can't reach it, as on a machine offline, has
 * none.
 */
async function localModels(request: APIRequestContext): Promise<string[]> {
  await expect
    .poll(
      async () => {
        const answer = await request.get("/api/v1/core/catalogs");
        const catalogs = ((await answer.json()) as { items?: Catalog[] }).items ?? [];
        const official = catalogs.find((c) => c.spec.name === "official");
        return Boolean(official?.status?.syncedAt || official?.status?.syncError);
      },
      { timeout: 60_000, message: "turning the marketplace on fetches the official catalog" },
    )
    .toBe(true);
  const answer = await request.get("/api/v1/catalog/items", { params: { kind: "model" } });
  expect(answer.ok(), await answer.text()).toBe(true);
  return (((await answer.json()) as { items?: { name: string }[] }).items ?? []).map((item) => item.name);
}
