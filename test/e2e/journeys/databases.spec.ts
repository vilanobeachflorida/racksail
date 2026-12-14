import { randomBytes } from "node:crypto";
import type { Page } from "@playwright/test";
import { follow, visit } from "./edge";
import { applyPreview, choose, lastSegment, openAccount, turnOn } from "./flows";
import { expect, test } from "./panel";

// Databases: a MariaDB server, a database of an account's on it and a user
// with all access to it, then Adminer, published through the edge behind
// the panel's sign-in, which the database opens in as that user.

/** Fills a field of a resource form by its label, which says when the field is required. */
function field(page: Page, role: "textbox" | "combobox", label: string) {
  return page.getByRole(role, { name: new RegExp(`^${label}( required)?$`) });
}

test("creates a database server, a database and its user, and opens the database in Adminer", async ({ page, panel }) => {
  await turnOn(page.request, "databases");
  await openAccount(page.request, "acme", "Acme");

  await test.step("a MariaDB server", async () => {
    await page.goto("/databases/servers/new");
    await field(page, "textbox", "Name").fill("main");
    await choose(page, field(page, "combobox", "Engine"), "MariaDB");
    await page.getByRole("button", { name: "Preview the change" }).click();
    await applyPreview(page);
    await expect(page.getByRole("heading", { level: 1, name: "main" })).toBeVisible({ timeout: 60_000 });
    await expect(page.getByText("Ready", { exact: true })).toBeVisible({ timeout: 120_000 });
  });

  let database = "";
  await test.step("a database of the account's on it", async () => {
    await page.goto("/databases/databases/new");
    await choose(page, field(page, "combobox", "Account"), "Acme");
    await field(page, "textbox", "Name").fill("acme_shop");
    await choose(page, field(page, "combobox", "Database server"), "main");
    await page.getByRole("button", { name: "Preview the change" }).click();
    await applyPreview(page);
    await expect(page.getByRole("heading", { level: 1, name: "acme_shop" })).toBeVisible({ timeout: 60_000 });
    await expect(page.getByText("Ready", { exact: true })).toBeVisible({ timeout: 120_000 });
    database = lastSegment(page);
  });

  await test.step("a user with all access to it", async () => {
    await page.getByRole("tab", { name: "Connect" }).click();
    await expect(page.getByRole("region", { name: "Users" })).toContainText("No user may use this database yet.");
    await page.getByRole("region", { name: "Users" }).getByRole("link", { name: "Add a user" }).click();
    await choose(page, field(page, "combobox", "Account"), "Acme");
    await page.getByRole("button", { name: "Add to Databases" }).click();
    await choose(page, field(page, "combobox", "Access"), "all");
    // The database is chosen by its name, from the databases there are.
    await choose(page, field(page, "combobox", "Database"), "acme_shop");
    // A password of the run's own, which the change carries as a secret.
    await field(page, "textbox", "Password").fill(randomBytes(18).toString("base64url"));
    await field(page, "textbox", "User name").fill("acme_shop");
    await page.getByRole("button", { name: "Preview the change" }).click();
    await applyPreview(page);
    await expect(page.getByRole("heading", { level: 1, name: "acme_shop" })).toBeVisible({ timeout: 60_000 });
    await expect(page.getByRole("main").getByRole("paragraph").filter({ hasText: /^Database user$/ })).toBeVisible();
    await expect(page.getByText("Ready", { exact: true })).toBeVisible({ timeout: 120_000 });
  });

  let adminer = "";
  await test.step("Adminer, behind the panel's sign-in", async () => {
    await page.goto("/databases");
    const region = page.getByRole("region", { name: "Adminer" });
    await region.getByRole("button", { name: "Set up Adminer" }).click();
    await applyPreview(page, "Set up Adminer");
    await expect(region.getByText("Ready", { exact: true })).toBeVisible({ timeout: 120_000 });
    const link = region.getByRole("link", { name: /^https:\/\/adminer-[a-z0-9]+\.localhost\/$/ });
    adminer = (await link.getAttribute("href")) ?? "";
    expect(adminer).not.toBe("");
    // The edge serves it with a certificate for its name, and sends
    // whoever isn't signed in to the panel to sign in first.
    const host = new URL(adminer).host;
    const answer = await visit(panel, host);
    expect(answer.names).toContain(host);
    expect(answer.status).toBe(302);
    expect(answer.headers.location).toContain("/api/v1/edge/sign-in?publication=");
  });

  await test.step("the database, opened in Adminer", async () => {
    await page.goto(`/databases/databases/${database}`);
    await page.getByRole("tab", { name: "Connect" }).click();
    await expect(page.getByRole("region", { name: "Users" })).toContainText("acme_shop");
    // What opens is Adminer at its own name, which only the edge serves,
    // with a ticket that signs in to the database as its user.
    const opened = page.context().waitForEvent("request", (r) => r.url().startsWith(adminer));
    const popup = page.waitForEvent("popup");
    await page.getByRole("button", { name: "Open in Adminer" }).click();
    const ticket = (await opened).url();
    await (await popup).close();
    expect(ticket).toMatch(/\?racksail-ticket=[\w-]+$/);
    // Someone signed in to the panel gets through the sign-in to Adminer
    // with the ticket, which signs in to the database as its user and
    // sends the browser on to the database's page.
    const hops = await follow(panel, ticket);
    expect(hops.map((h) => new URL(h.url).pathname)).toEqual(["/", "/api/v1/edge/sign-in", "/.racksail/sign-in", "/", "/"]);
    expect(hops[3]?.url).toBe(ticket);
    expect(hops[3]?.status).toBe(302);
    const landed = new URL(hops[4]?.url ?? "");
    expect(landed.searchParams.get("server")).toBe("localhost:/run/racksail-db/main/mysqld.sock");
    expect(landed.searchParams.get("username")).toBe("acme_shop");
    expect(landed.searchParams.has("racksail-ticket")).toBe(false);
    const last = hops.at(-1);
    expect(last?.status).toBe(200);
    expect(last?.body).toContain(`<title>Database: ${landed.searchParams.get("db")} - Adminer</title>`);
    expect(last?.body).toContain("Logged as: acme_shop");
    expect(last?.body).toContain("No tables.");
    // A ticket signs in once: the same link again gets through the panel's
    // sign-in to Adminer, which refuses it.
    const again = await follow(panel, ticket);
    expect(again.at(-1)?.status).toBe(403);
    expect(again.at(-1)?.body).toContain("This link was used already or has expired.");
  });
});
