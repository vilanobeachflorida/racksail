import { readFileSync } from "node:fs";
import path from "node:path";
import type { CDPSession, Page } from "@playwright/test";
import { expect, test } from "./panel";
import { Authenticator } from "./totp";

// Signing in to a panel that asks, as a server does: the first admin from
// the setup code, then a password, an authenticator app, a recovery code
// and a passkey, each signing the admin in on its own.
test.use({ signIn: true });

const admin = { username: "ada", name: "Ada Lovelace", password: "correct horse battery staple" };

async function signOut(page: Page) {
  const answer = await page.request.post("/api/v1/auth/sign-out");
  expect(answer.status()).toBe(204);
  await page.context().clearCookies({ name: "racksail_session" });
}

async function withPassword(page: Page) {
  await page.goto("/");
  await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
  await page.getByLabel("Username", { exact: true }).fill(admin.username);
  await page.getByLabel("Password", { exact: true }).fill(admin.password);
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
}

async function signedIn(page: Page) {
  await expect(page.getByRole("navigation", { name: "Main" })).toBeVisible();
  const session = await (await page.request.get("/api/v1/session")).json();
  expect(session.user.username).toBe(admin.username);
}

/** Answers "confirm it's you" with the password, when the panel asks. */
async function confirmIfAsked(page: Page) {
  const dialog = page.getByRole("dialog", { name: "Confirm it's you" });
  const asked = await dialog
    .waitFor({ timeout: 3_000 })
    .then(() => true)
    .catch(() => false);
  if (asked) {
    await dialog.getByRole("textbox", { name: "Password" }).fill(admin.password);
    await dialog.getByRole("button", { name: "Check and continue" }).click();
    await expect(dialog).toBeHidden();
  }
}

/** A passkey the browser holds itself, as a phone or a security key would. */
async function virtualAuthenticator(page: Page): Promise<CDPSession> {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("WebAuthn.enable");
  await cdp.send("WebAuthn.addVirtualAuthenticator", {
    options: {
      protocol: "ctap2",
      transport: "internal",
      hasResidentKey: true,
      hasUserVerification: true,
      isUserVerified: true,
      automaticPresenceSimulation: true,
    },
  });
  return cdp;
}

test("signs in with a password, an authenticator app, a recovery code and a passkey", async ({ page, panel }) => {
  test.setTimeout(5 * 60_000);

  await test.step("the first admin, made with the setup code", async () => {
    const code = readFileSync(path.join(panel.data, "state", "setup-code"), "utf8").trim();
    await page.goto("/");
    await expect(page.getByRole("heading", { name: "Welcome to Racksail" })).toBeVisible();
    await page.getByLabel("Setup code", { exact: true }).fill(code);
    await page.getByLabel("Username", { exact: true }).fill(admin.username);
    await page.getByLabel("Name", { exact: true }).fill(admin.name);
    await page.getByLabel("New password", { exact: true }).fill(admin.password);
    await page.getByRole("button", { name: "Make the admin and sign in" }).click();
    await signedIn(page);
    // The code works once.
    expect(() => readFileSync(path.join(panel.data, "state", "setup-code"))).toThrow();
  });

  await test.step("a password", async () => {
    await signOut(page);
    await page.goto("/");
    await page.getByLabel("Username", { exact: true }).fill(admin.username);
    await page.getByLabel("Password", { exact: true }).fill("not the password at all");
    await page.getByRole("button", { name: "Sign in", exact: true }).click();
    await expect(page.getByText("The username or password isn't right.")).toBeVisible();
    await withPassword(page);
    await signedIn(page);
  });

  let app: Authenticator | undefined;
  let recovery = "";
  await test.step("an authenticator app", async () => {
    await page.goto("/settings/security");
    await page.getByRole("button", { name: "Set up", exact: true }).first().click();
    await confirmIfAsked(page);
    const setup = page.getByRole("dialog");
    const secret = (await setup.getByLabel("Secret", { exact: true }).inputValue()).replace(/\s/g, "");
    expect(secret).toMatch(/^[A-Z2-7]{16,}$/);
    app = new Authenticator(secret);
    await setup.getByLabel("Code", { exact: true }).fill(await app.code());
    await setup.getByRole("button", { name: "Turn it on" }).click();
    await expect(setup.getByText("Your authenticator app is set up")).toBeVisible();
    // The recovery codes are shown once, to keep apart from the phone.
    const codes = setup.getByRole("list", { name: "Recovery codes" }).getByRole("listitem");
    await expect(codes.first()).toBeVisible();
    recovery = (await codes.first().innerText()).trim();
    expect(recovery.length).toBeGreaterThan(6);
    await setup.getByRole("button", { name: "I've kept it" }).click();

    await signOut(page);
    await withPassword(page);
    await expect(page.getByRole("heading", { name: "One more step" })).toBeVisible();
    await page.getByLabel("Code", { exact: true }).fill("000000");
    await page.getByRole("button", { name: "Continue" }).click();
    await expect(page.getByText("That code isn't right, or it was used already.")).toBeVisible();
    await page.getByLabel("Code", { exact: true }).fill(await app.code());
    await page.getByRole("button", { name: "Continue" }).click();
    await signedIn(page);
  });

  await test.step("a recovery code, in place of the second step", async () => {
    await signOut(page);
    await withPassword(page);
    await expect(page.getByRole("heading", { name: "One more step" })).toBeVisible();
    await page.getByRole("button", { name: "A recovery code" }).click();
    await page.getByRole("textbox").first().fill(recovery);
    await page.getByRole("button", { name: "Continue" }).click();
    await signedIn(page);
    // Each code signs in once.
    await page.goto("/settings/security");
    await expect(page.getByText(/You have \d+ recovery codes? left\./)).toBeVisible();
  });

  await test.step("a passkey, which signs in on its own", async () => {
    await virtualAuthenticator(page);
    await page.goto("/settings/security");
    await page.getByRole("button", { name: "Add a passkey" }).first().click();
    const add = page.getByRole("dialog", { name: "Add a passkey" });
    await add.getByLabel("Name", { exact: true }).fill("Virtual key");
    await add.getByRole("button", { name: "Add a passkey" }).click();
    await confirmIfAsked(page);
    await expect(page.getByText("Virtual key")).toBeVisible();

    await signOut(page);
    await page.goto("/");
    await page.getByRole("button", { name: "Sign in with a passkey" }).click();
    await signedIn(page);
  });
});
