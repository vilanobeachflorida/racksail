import type { APIRequestContext } from "@playwright/test";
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
