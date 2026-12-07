import { visit } from "./edge";
import { applyPreview, turnOn } from "./flows";
import { expect, test } from "./panel";

// Containers: an app from an image, published with HTTPS through the edge
// at a host name of its own.

test("installs a container app and publishes it through the edge", async ({ page, panel }) => {
  await turnOn(page.request, "containers");
  await page.goto("/containers");
  await page.getByRole("main").getByRole("link", { name: "Install an app" }).first().click();
  await expect(page.getByRole("combobox", { name: "Owner" })).toHaveText("This server");
  await page.getByRole("textbox", { name: "Image (required)" }).fill("traefik/whoami:v1.10");
  await page.getByRole("textbox", { name: "Name (required)" }).fill("whoami");
  await page.getByRole("switch", { name: "It has a web interface" }).click();
  await page.getByRole("textbox", { name: "Its port in the container" }).fill("80");
  await expect(page.getByRole("checkbox", { name: "Publish it with HTTPS through the server's web edge" })).toBeChecked();
  await page.getByRole("textbox", { name: "Host name" }).fill("whoami.example.com");
  await page.getByRole("radio", { name: "Everyone, for interfaces with a sign-in of their own" }).click();
  await page.getByRole("button", { name: "Preview the change" }).click();
  await applyPreview(page, "Install whoami");

  await expect(page.getByRole("heading", { level: 1, name: "whoami" })).toBeVisible({ timeout: 60_000 });
  const container = page.getByRole("region", { name: "Container" });
  await expect(container.getByRole("definition").first()).toHaveText("Running", { timeout: 120_000 });
  await expect(container).toContainText("docker.io/traefik/whoami:v1.10");
  const web = page.getByRole("region", { name: "Web interface" });
  await expect(web.getByRole("link", { name: "whoami.example.com" })).toHaveAttribute("href", "https://whoami.example.com");
  await expect(page.getByRole("link", { name: "Open the web interface" })).toHaveAttribute("href", "https://whoami.example.com");
  await expect(web).toContainText("Everyone, for interfaces with a sign-in of their own");

  // The edge serves the name with a certificate for it and hands visitors
  // to the app's port on the server, where whoami answers with the
  // request that reached it: the visitor's, as the edge passes it on.
  await expect
    .poll(async () => (await visit(panel, "whoami.example.com").catch(() => undefined))?.status, { timeout: 60_000 })
    .toBe(200);
  const answer = await visit(panel, "whoami.example.com", "/hello?from=journey");
  expect(answer.names).toContain("whoami.example.com");
  expect(answer.status).toBe(200);
  expect(answer.body).toMatch(/^Hostname: \S+\n/);
  expect(answer.body).toContain("IP: 127.0.0.1\n");
  expect(answer.body).toContain("GET /hello?from=journey HTTP/1.1\r\n");
  expect(answer.body).toContain("Host: whoami.example.com\r\n");
  expect(answer.body).toContain("X-Forwarded-Proto: https\r\n");
  expect(answer.body).toContain("X-Forwarded-Host: whoami.example.com\r\n");
});
