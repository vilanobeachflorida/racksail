import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import type { Kind } from "@/app/screens/resources/kinds";
import { shellMessages } from "@/lib/i18n";
import { axeTimeout, axeViolations } from "@/test/axe";
import { fakeApi, fakeLive, json, renderShell } from "@/test/render";
import { databaseKind, hiddenKind, siteKind } from "@/test/resources";

// What uses the edge's certificates, named as the panel's own kinds name
// them: sites and uploaded certificates by their names, and publications,
// which have no screens, by their hosts.
const sites = { ...siteKind, ui: { ...siteKind.ui, titleField: "name" } } as Kind;
const uploads = {
  ...databaseKind,
  name: "web.certificate",
  module: "web",
  title: "Certificate",
  plural: "certificates",
  prefix: "cert",
  scope: "account",
  path: "/api/v1/web/certificates",
} as Kind;
const publications = {
  ...hiddenKind,
  name: "core.publication",
  title: "Publication",
  plural: "publications",
  prefix: "pub",
  path: "/api/v1/core/publications",
  ui: { ...hiddenKind.ui, titleField: "host" },
} as Kind;

const resource = (id: string, kind: string, spec: Record<string, unknown>) => ({
  id,
  kind,
  scope: { level: "server" },
  generation: 1,
  revision: 1,
  createdAt: "2026-11-01T10:00:00Z",
  updatedAt: "2026-11-01T10:00:00Z",
  spec,
  status: { phase: "ready" },
});

// The edge's own ID for the routes that serve the panel, which no resource has.
const panelOwner = "panel_00000000000000000000000000";

const shell = {
  "GET /api/v1/jobs": () => json({ jobs: [] }),
  "GET /api/v1/events": () => json({ events: [] }),
  "GET /api/v1/kinds": () => json({ kinds: [sites, uploads, publications] }),
  "GET /api/v1/web/sites/site_01": () => json(resource("site_01", "web.site", { name: "shop" })),
  // A site the person may not see is known by its ID alone.
  "GET /api/v1/web/sites/site_02": () =>
    json({ type: "about:blank", status: 404, code: "core.not_found" }, 404),
  "GET /api/v1/web/certificates/cert_01": () =>
    json(resource("cert_01", "web.certificate", { name: "Old wildcard" })),
  "GET /api/v1/core/publications/pub_01": () =>
    json(resource("pub_01", "core.publication", { host: "webmail.example.com" })),
};

const inDays = (days: number) => new Date(Date.now() + days * 24 * 60 * 60 * 1000).toISOString();

const certificates = [
  {
    subject: "shop.example.com",
    names: ["shop.example.com"],
    source: "acme",
    issuer: "R11",
    notAfter: inDays(60),
    status: "valid",
    owners: ["site_01", panelOwner],
    renewable: true,
  },
  {
    subject: "cert_01",
    names: ["old.example.com"],
    source: "uploaded",
    issuer: "Example CA",
    notAfter: inDays(5),
    status: "valid",
    owners: ["site_02"],
  },
  {
    subject: "mail.example.com",
    bundle: "svccert_01/bundle",
    source: "acme",
    status: "failed",
    error: "too many certificates already issued",
    owners: ["pub_01"],
  },
];

describe("the certificates page", () => {
  it("lists the edge's certificates, those needing a look first, and renews one", {
    timeout: axeTimeout(1),
  }, async () => {
    const user = userEvent.setup();
    const renewed: string[] = [];
    const api = fakeApi({
      ...shell,
      "GET /api/v1/edge/certificates": () => json({ certificates }),
      "POST /api/v1/edge/certificates/shop.example.com/renew": () => {
        renewed.push("shop.example.com");
        return json({ subject: "shop.example.com" });
      },
    });
    const { container } = renderShell({
      modules: [],
      messages: shellMessages,
      api,
      path: "/settings/certificates",
    });
    expect(
      await screen.findByRole("heading", { level: 1, name: "Certificates" }),
    ).toBeInTheDocument();
    const list = await screen.findByRole("list", { name: "Certificates" });
    const rows = within(list).getAllByRole("listitem");
    // What failed and what expires soon come before what is fine.
    expect(rows.map((r) => r.querySelector("[translate=no]")?.textContent)).toEqual([
      "mail.example.com",
      "old.example.com",
      "shop.example.com",
    ]);
    expect(within(rows[0] as HTMLElement).getByText("Failed")).toBeInTheDocument();
    expect(
      within(rows[0] as HTMLElement).getByText("too many certificates already issued"),
    ).toBeInTheDocument();
    // A publication has no screen to link to.
    expect(
      await within(rows[0] as HTMLElement).findByText("webmail.example.com"),
    ).toBeInTheDocument();
    expect(within(rows[0] as HTMLElement).queryByRole("link")).toBeNull();
    expect(within(rows[0] as HTMLElement).queryByText("pub_01")).toBeNull();
    const upload = rows[1] as HTMLElement;
    expect(within(upload).getByText("Uploaded")).toBeInTheDocument();
    // An upload is named as it was uploaded, not by the ID it's kept under.
    expect(await within(upload).findByRole("link", { name: "Old wildcard" })).toHaveAttribute(
      "href",
      "/web/certificates/cert_01",
    );
    expect(within(upload).queryByText("cert_01")).toBeNull();
    expect(await within(upload).findByText("site_02")).toBeInTheDocument();
    // Only what the edge keeps itself can be renewed here.
    expect(within(upload).queryByRole("button")).toBeNull();
    expect(within(rows[0] as HTMLElement).queryByRole("button")).toBeNull();
    const shop = rows[2] as HTMLElement;
    expect(within(shop).getByText("Public authority")).toBeInTheDocument();
    expect(await within(shop).findByRole("link", { name: "shop" })).toHaveAttribute(
      "href",
      "/web/sites/site_01",
    );
    expect(within(shop).getByText("The panel")).toBeInTheDocument();
    expect(within(shop).queryByText(/site_01|panel_/)).toBeNull();
    await user.click(within(shop).getByRole("button", { name: "Renew now" }));
    await waitFor(() => expect(renewed).toEqual(["shop.example.com"]));
    expect(await axeViolations(container)).toEqual([]);
  });

  it("offers no renewal to people who may only look", async () => {
    const api = fakeApi({
      ...shell,
      "GET /api/v1/edge/certificates": () => json({ certificates }),
    });
    renderShell({
      modules: [],
      messages: shellMessages,
      api,
      path: "/settings/certificates",
      can: (permission) => permission !== "core.certificate.renew",
    });
    const list = await screen.findByRole("list", { name: "Certificates" });
    expect(within(list).queryByRole("button", { name: "Renew now" })).toBeNull();
  });

  it("follows the certificates as the edge obtains, renews and drops them", async () => {
    let loads = 0;
    const api = fakeApi({
      ...shell,
      "GET /api/v1/edge/certificates": () => {
        loads++;
        return json({ certificates: [{ ...certificates[0], status: "obtaining" }] });
      },
    });
    const { live, sources } = fakeLive();
    renderShell({
      modules: [],
      messages: shellMessages,
      api,
      live,
      path: "/settings/certificates",
    });
    const list = await screen.findByRole("list", { name: "Certificates" });
    expect(within(list).getByText("Being obtained")).toBeInTheDocument();
    const stream = sources.find((s) => s.url === "/api/v1/edge/certificates/stream");
    expect(stream).toBeDefined();
    act(() => stream?.open());
    act(() => stream?.emit("certificates", { certificates }));
    expect(await within(list).findByText("old.example.com")).toBeInTheDocument();
    expect(within(list).queryByText("Being obtained")).toBeNull();
    expect(within(list).getAllByRole("listitem")).toHaveLength(3);
    act(() => stream?.emit("certificates", { certificates: [] }));
    expect(await screen.findByText("No certificates yet")).toBeInTheDocument();
    // The stream says what changed: the page never asks again by itself.
    expect(loads).toBe(1);
  });

  it("says when the edge has none yet", async () => {
    const api = fakeApi({
      ...shell,
      "GET /api/v1/edge/certificates": () => json({ certificates: [] }),
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/certificates" });
    expect(await screen.findByText("No certificates yet")).toBeInTheDocument();
  });
});
