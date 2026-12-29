import type { APIRequestContext, Page } from "@playwright/test";
import { applyPreview, turnOn } from "./flows";
import { expect, test } from "./panel";
import { offered, scriptedProvider } from "./provider";

// The assistant, answering from a provider that follows a script. Asked
// for a DNS zone, the model finds the tool that makes one and calls it,
// which only proposes the change: the zone is made once the person has
// reviewed the change set and applied it in the panel.

const zone = "example.net";
const done = `The zone ${zone} is ready for you to review and apply.`;

/** The title of the API a new provider speaks unless told otherwise: the first the panel lists. */
async function firstApi(request: APIRequestContext): Promise<string> {
  const answer = await request.get("/api/v1/ai/provider-types");
  expect(answer.ok(), await answer.text()).toBe(true);
  const title = ((await answer.json()) as { types: { title: string }[] }).types[0]?.title ?? "";
  expect(title).not.toBe("");
  return title;
}

test("proposes a change set from a scripted model, which the person applies", async ({ page }) => {
  await turnOn(page.request, "dns", "ai");
  const provider = await scriptedProvider([
    { toolCalls: [{ name: "find_tools", arguments: { query: "DNS zone" } }] },
    { toolCalls: [{ name: "createDnsZone", arguments: { body: { scope: { level: "server" }, spec: { name: zone } } } }] },
    { text: done },
  ]);
  try {
    await test.step("a provider of models", async () => {
      // The script speaks the chat completions API, the one a new provider starts with.
      const api = await firstApi(page.request);
      await page.goto("/ai/providers");
      await page.getByRole("main").getByRole("button", { name: "Add a provider" }).click();
      await expect(page.getByRole("combobox", { name: "API" })).toHaveText(api);
      await page.getByRole("textbox", { name: "Name" }).fill("scripted");
      await page.getByRole("textbox", { name: "Address" }).fill(provider.baseURL);
      await page.getByRole("textbox", { name: "Models" }).fill("scripted-model");
      await page.getByRole("button", { name: "Preview the change" }).click();
      await applyPreview(page, "Add the provider scripted");
      const added = page.getByRole("main").getByRole("listitem").filter({ hasText: provider.baseURL });
      await expect(added).toContainText(api, { timeout: 60_000 });
      await expect(added).toContainText("scripted-model");
    });

    await test.step("a question in the dock, and the change it proposes", async () => {
      await page.goto("/ai");
      await expect(page.getByRole("main")).toContainText("scripted/scripted-model");
      await page.getByRole("main").getByRole("button", { name: "Open the assistant" }).click();
      const dock = page.getByRole("complementary", { name: "Assistant" });
      await dock.getByRole("textbox", { name: "Message to the assistant" }).fill(`Add a DNS zone for ${zone}`);
      await dock.getByRole("button", { name: "Send" }).click();
      await expect(dock.getByText(done)).toBeVisible({ timeout: 60_000 });
      await expect(dock).toContainText(/find_tools\s*Done/);
      await expect(dock).toContainText(/createDnsZone\s*Previewed/);
      // The model was offered the tool once it had found it, and was told
      // the change waits for the person.
      expect(offered(provider.requests[0] ?? { model: "", messages: [] })).not.toContain("createDnsZone");
      expect(offered(provider.requests[1] ?? { model: "", messages: [] })).toContain("createDnsZone");
      expect(provider.requests[2]?.messages.at(-1)?.content).toContain("is a preview");
      const zones = (await (await page.request.get("/api/v1/dns/zones")).json()) as { items?: { spec: { name: string } }[] };
      expect(zones.items?.map((z) => z.spec.name) ?? []).not.toContain(zone);
      await dock.getByRole("link", { name: "Preview the change" }).click();
    });

    await test.step("the change reviewed and applied", async () => {
      await expect(page).toHaveURL(/\/changes\/chg_/);
      const change = page.getByRole("region", { name: "Create zone" });
      await expect(change.getByRole("list", { name: "Changed fields" }).first()).toContainText(zone);
      await expect(page.getByRole("region", { name: "Details" })).toContainText("through the assistant");
      await change.getByRole("button", { name: "Apply", exact: true }).click();
      await expect(change.getByText("Applied", { exact: true })).toBeVisible({ timeout: 60_000 });
      await page.goto("/dns");
      await expect(page.getByRole("table", { name: "DNS zones" }).getByRole("row", { name: new RegExp(`^${zone.replace(".", "\\.")} `) })).toContainText("Ready", {
        timeout: 60_000,
      });
    });
  } finally {
    await provider.close();
  }
});

/** Holds the terminal's font back, as a slow line does the first time, until what it returns is called. */
async function lateFont(page: Page): Promise<() => void> {
  let come = () => {};
  const held = new Promise<void>((resolve) => {
    come = resolve;
  });
  await page.route(/jetbrains-mono[^/]*\.woff2$/, async (route) => {
    await held;
    await route.continue();
  });
  return come;
}

// The assistant terminal, whose program racksail dev has a stand-in for:
// the person sets it up and signs in to it in the dock, it works with the
// panel's tools, and a change that needs the person's approval is only
// previewed, whatever the program asked them.
test("runs a person's own assistant in the dock's terminal", async ({ page }) => {
  await turnOn(page.request, "dns", "ai");
  const added = await page.request.post("/api/v1/dns/zones", { data: { scope: { level: "server" }, spec: { name: zone } } });
  expect(added.status(), await added.text()).toBe(202);
  const zoneID = ((await added.json()) as { changes: { id: string }[] }).changes[0]?.id ?? "";
  const main = page.getByRole("main");
  const dock = page.getByRole("complementary", { name: "Assistant" });
  const screen = dock.locator(".xterm-rows");
  const type = async (line: string) => {
    await dock.locator("textarea.xterm-helper-textarea").focus();
    await page.keyboard.type(line);
    await page.keyboard.press("Enter");
  };

  const fontComes = await lateFont(page);
  await test.step("set up from the assistant's page", async () => {
    await page.goto("/ai/terminal");
    await main.getByRole("checkbox", { name: /terms/ }).check();
    await main.getByRole("button", { name: "Set it up" }).click();
    await applyPreview(page, "Set up Claude Code");
    await dock.getByRole("button", { name: "Start", exact: true }).click({ timeout: 60_000 });
    await expect(screen).toContainText("paste the code here", { timeout: 60_000 });
  });

  await test.step("every line in sight once its font has come", async () => {
    const lines = screen.locator("> div");
    const before = await lines.count();
    fontComes();
    // Its letters are of another height than those of the font that stood in for it.
    await expect.poll(() => lines.count()).not.toBe(before);
    const shown = await screen.boundingBox();
    const room = await dock.locator('[data-slot="terminal"]').boundingBox();
    expect((shown?.y ?? 0) + (shown?.height ?? 0)).toBeLessThanOrEqual((room?.y ?? 0) + (room?.height ?? 0));
  });

  await test.step("signed in to in the terminal, with the panel's tools", async () => {
    await type("a-code");
    await expect(screen).toContainText("Signed in with your own account");
    await type("tools");
    await expect(screen).toContainText(/The panel offers \d+ tools/);
  });

  await test.step("a change that needs approval, only previewed", async () => {
    const spec = { zone: zoneID, name: "shop", type: "A", value: "192.0.2.10" };
    await type(`call createDnsRecord ${JSON.stringify({ body: { scope: { level: "server" }, spec } })}`);
    await expect(screen).toContainText("apply its change set in the panel", { timeout: 60_000 });
    const records = (await (await page.request.get("/api/v1/dns/records")).json()) as { items?: { spec: { name: string } }[] };
    expect(records.items?.map((r) => r.spec.name)).toContain("www");
    expect(records.items?.map((r) => r.spec.name)).not.toContain("shop");
  });

  await test.step("still there after the chat and another screen", async () => {
    await dock.getByRole("button", { name: "Chat" }).click();
    await expect(screen).toBeHidden();
    await page.getByRole("navigation", { name: "Main" }).getByRole("link", { name: "Home", exact: true }).click();
    await dock.getByRole("button", { name: "Claude Code" }).click();
    await expect(screen).toContainText("apply its change set in the panel");
  });

  await test.step("removed with what it kept", async () => {
    await page.goto("/ai/terminal");
    await main.getByRole("button", { name: "Remove it" }).click();
    await applyPreview(page, "Remove Claude Code");
    await expect(main.getByRole("button", { name: "Set it up" })).toBeVisible({ timeout: 60_000 });
  });
});
