import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import screenMessages from "@/app/screens/messages/en.json";
import { builtinTheme } from "@/design/theme/spec";
import type { PanelSession } from "@/lib/api/session";
import { shellMessages } from "@/lib/i18n";
import { axeTimeout, axeViolations } from "@/test/axe";
import { fileToSend } from "@/test/files";
import { fakeApi, json, renderWithProviders } from "@/test/render";
import { changeSet } from "@/test/resources";
import { SessionProvider } from "../identity/session";
import { PanelThemes } from "./panel-themes";

const messages = { ...shellMessages, ...screenMessages };

function session(home: PanelSession["user"]["home"], permissions = ["*"]): PanelSession {
  return {
    user: { id: "user_ada", name: "Ada", username: "ada", ...(home ? { home } : {}) },
    permissions,
    modules: {},
  };
}

const acme = { ...builtinTheme("racksail"), id: "acme", name: "Acme", version: "2.1.0" };
const resource = (spec: Record<string, unknown>) => ({
  id: "theme_01jq0000000000000000000001",
  kind: "core.theme",
  scope: { level: "server" },
  revision: 3,
  generation: 3,
  createdAt: "2026-10-15T12:00:00Z",
  updatedAt: "2026-10-15T12:00:00Z",
  spec: { theme: acme, files: { "logo.svg": "a".repeat(64) }, ...spec },
  status: {},
});

interface Sent {
  method: string;
  path: string;
  search: string;
  type: string | null;
  body: string;
}

function panel(existing: ReturnType<typeof resource> | null) {
  const sent: Sent[] = [];
  const record =
    (handler: (request: Request) => Response | Promise<Response>) => async (request: Request) => {
      const url = new URL(request.url);
      sent.push({
        method: request.method,
        path: url.pathname,
        search: url.search,
        type: request.headers.get("Content-Type"),
        body: await request.clone().text(),
      });
      return handler(request);
    };
  const preview = changeSet({ id: "chg_theme", title: "Change the theme" });
  const api = fakeApi({
    "GET /api/v1/core/themes": record(() => json({ items: existing ? [existing] : [] })),
    "POST /api/v1/themes/packages": record(() =>
      json({ theme: acme, files: { "logo.svg": "b".repeat(64) } }),
    ),
    "POST /api/v1/core/themes": record(() => json(preview)),
    "PUT /api/v1/core/themes/theme_01jq0000000000000000000001": record(() => json(preview)),
    "DELETE /api/v1/core/themes/theme_01jq0000000000000000000001": record(() => json(preview)),
    "POST /api/v1/changesets/chg_theme/apply": record(() =>
      json({ ...preview, dryRun: false, state: "applying" }),
    ),
  });
  return { api, sent };
}

function render(who: PanelSession, existing: ReturnType<typeof resource> | null = null) {
  const { api, sent } = panel(existing);
  const result = renderWithProviders(
    <SessionProvider value={{ session: who, refresh: async () => {} }}>
      <PanelThemes />
    </SessionProvider>,
    { api, messages },
  );
  return { ...result, sent };
}

describe("the theme the panel applies", () => {
  it("is set by admins for the server from an uploaded package, after a preview", {
    timeout: axeTimeout(1),
  }, async () => {
    const user = userEvent.setup();
    const { container, sent } = render(session({ level: "server" }));
    const card = await screen.findByRole("region", { name: "The server's theme" });
    expect(await within(card).findByText("Racksail's own theme, for now.")).toBeInTheDocument();
    const pkg = fileToSend(new Uint8Array([0x50, 0x4b, 3, 4]), "acme.zip", {
      type: "application/zip",
    });
    await user.upload(within(card).getByLabelText("Upload a theme package"), pkg);
    const dialog = await screen.findByRole("dialog", { name: "Preview the change" });
    const upload = sent.find((s) => s.path === "/api/v1/themes/packages");
    expect(upload?.search).toBe("?owner=server");
    expect(upload?.type).toBe("application/zip");
    const create = sent.find((s) => s.method === "POST" && s.path === "/api/v1/core/themes");
    expect(create?.search).toBe("?dryRun=true");
    expect(JSON.parse(create?.body ?? "{}")).toEqual({
      scope: { level: "server" },
      spec: { theme: acme, files: { "logo.svg": "b".repeat(64) } },
    });
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));
    await waitFor(() =>
      expect(sent.some((s) => s.path === "/api/v1/changesets/chg_theme/apply")).toBe(true),
    );
    expect(await axeViolations(container)).toEqual([]);
  });

  it("keeps its brand name and custom CSS, changes them, and goes back to Racksail's", async () => {
    const user = userEvent.setup();
    const { sent } = render(
      session({ level: "server" }),
      resource({ brandName: "Acme Hosting", customCSS: "h1 { letter-spacing: 1px; }" }),
    );
    const card = await screen.findByRole("region", { name: "The server's theme" });
    expect(await within(card).findByText("Now: Acme 2.1.0")).toBeInTheDocument();
    expect(within(card).getByRole("alert")).toHaveTextContent(/restyles the panel for everyone/);
    const brand = within(card).getByRole("textbox", { name: "Brand name" });
    await user.clear(brand);
    await user.type(brand, "Acme Cloud");
    await user.click(within(card).getByRole("button", { name: "Preview the brand name change" }));
    await screen.findByRole("dialog", { name: "Preview the change" });
    const put = sent.find((s) => s.method === "PUT");
    expect(put?.search).toBe("?dryRun=true");
    expect(JSON.parse(put?.body ?? "{}")).toEqual({
      revision: 3,
      spec: {
        theme: acme,
        files: { "logo.svg": "a".repeat(64) },
        brandName: "Acme Cloud",
        customCSS: "h1 { letter-spacing: 1px; }",
      },
    });
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    await user.click(within(card).getByRole("button", { name: "Go back to Racksail's theme" }));
    await screen.findByRole("dialog", { name: "Preview the change" });
    expect(sent.find((s) => s.method === "DELETE")?.search).toBe("?dryRun=true&revision=3");
  });

  it("is set by resellers for their customers, without custom CSS", async () => {
    const user = userEvent.setup();
    const { sent } = render(session({ level: "reseller", id: "rsl_01" }), {
      ...resource({}),
      scope: { level: "reseller", id: "rsl_01" } as never,
    });
    const card = await screen.findByRole("region", { name: "Your customers' theme" });
    expect(await within(card).findByText("Now: Acme 2.1.0")).toBeInTheDocument();
    expect(within(card).queryByRole("textbox", { name: "Custom CSS" })).not.toBeInTheDocument();
    expect(sent[0]?.search).toBe("?scope=reseller%3Arsl_01&limit=1");
    const pkg = fileToSend(new Uint8Array([0x50, 0x4b, 3, 4]), "shop.zip", {
      type: "application/zip",
    });
    await user.upload(within(card).getByLabelText("Upload a theme package"), pkg);
    await screen.findByRole("dialog", { name: "Preview the change" });
    expect(sent.find((s) => s.path === "/api/v1/themes/packages")?.search).toBe(
      "?owner=reseller%3Arsl_01",
    );
  });

  it("isn't there for an account's people, or without the permission", async () => {
    render(session({ level: "account", id: "acct_01" }));
    render(session({ level: "server" }, ["*.read"]));
    expect(screen.queryByRole("region")).not.toBeInTheDocument();
  });
});
