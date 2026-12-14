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

// A resource as a list cut to its kind's title field gives it.
const named = (id: string, kind: string, spec: Record<string, unknown>) => ({ id, kind, spec });

type Route = (request: Request) => Response;

const shell: Record<string, Route> = {
  "GET /api/v1/jobs": () => json({ jobs: [] }),
  "GET /api/v1/events": () => json({ events: [] }),
  "GET /api/v1/kinds": () => json({ kinds: [sites, uploads, publications] }),
  // A site the person may not see, site_02, isn't in their list, and is
  // known by its ID alone.
  "GET /api/v1/web/sites": () => json({ items: [named("site_01", "web.site", { name: "shop" })] }),
  "GET /api/v1/web/certificates": () =>
    json({ items: [named("cert_01", "web.certificate", { name: "Old wildcard" })] }),
  "GET /api/v1/core/publications": () =>
    json({ items: [named("pub_01", "core.publication", { host: "webmail.example.com" })] }),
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
    owners: ["site_01"],
    panel: true,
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
    let answer = () => {};
    const api = fakeApi({
      ...shell,
      "GET /api/v1/edge/certificates": () => json({ certificates }),
      "POST /api/v1/edge/certificates/shop.example.com/renew": () =>
        new Promise<Response>((resolve) => {
          answer = () => {
            renewed.push("shop.example.com");
            resolve(json({ subject: "shop.example.com" }));
          };
        }),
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
    const failed = rows[0] as HTMLElement;
    expect(within(failed).getByText("Failed")).toBeInTheDocument();
    // What went wrong in plain words, with the edge's own under Details.
    expect(
      within(failed).getByText("The edge couldn't get it on its last try."),
    ).toBeInTheDocument();
    expect(within(failed).queryByText("too many certificates already issued")).toBeNull();
    await user.click(within(failed).getByRole("button", { name: "Details" }));
    expect(within(failed).getByText("too many certificates already issued")).toBeInTheDocument();
    // A publication has no screen to link to.
    expect(await within(failed).findByText("webmail.example.com")).toBeInTheDocument();
    expect(within(failed).queryByRole("link")).toBeNull();
    expect(within(failed).queryByText("pub_01")).toBeNull();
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
    expect(within(failed).queryByRole("button", { name: /^Renew now/ })).toBeNull();
    const shop = rows[2] as HTMLElement;
    expect(within(shop).getByText("Public authority")).toBeInTheDocument();
    expect(await within(shop).findByRole("link", { name: "shop" })).toHaveAttribute(
      "href",
      "/web/sites/site_01",
    );
    expect(within(shop).getByText("The panel")).toBeInTheDocument();
    expect(within(shop).queryByText(/site_01|panel_/)).toBeNull();
    // The button says which certificate it renews, and that it is at it
    // until the edge answers.
    const renew = within(shop).getByRole("button", { name: "Renew now: shop.example.com" });
    await user.click(renew);
    await waitFor(() => expect(renew).toHaveAttribute("aria-busy", "true"));
    expect(renew).toBeDisabled();
    expect(renewed).toEqual([]);
    answer();
    await waitFor(() => expect(renewed).toEqual(["shop.example.com"]));
    await waitFor(() => expect(renew).not.toHaveAttribute("aria-busy"));
    expect(await axeViolations(container)).toEqual([]);
  });

  it("says the panel uses a certificate though the panel is no resource", async () => {
    const api = fakeApi({
      ...shell,
      "GET /api/v1/edge/certificates": () =>
        json({
          certificates: [
            {
              subject: "panel.example.com",
              names: ["panel.example.com"],
              source: "acme",
              status: "valid",
              notAfter: inDays(60),
              panel: true,
            },
          ],
        }),
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/certificates" });
    const list = await screen.findByRole("list", { name: "Certificates" });
    const [row] = within(list).getAllByRole("listitem") as HTMLElement[];
    const users = within(row as HTMLElement);
    expect(users.getByText("Used by")).toBeInTheDocument();
    expect(users.getByText("The panel")).toBeInTheDocument();
    expect(users.queryByText(/^panel_/)).toBeNull();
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
    expect(within(list).queryByRole("button", { name: /^Renew now/ })).toBeNull();
  });

  it("names where a certificate comes from only when the edge knows", async () => {
    const api = fakeApi({
      ...shell,
      "GET /api/v1/edge/certificates": () =>
        json({
          certificates: [
            { subject: "localhost", source: "local", status: "obtaining", renewable: true },
            {
              subject: "mail.example.com",
              bundle: "svccert_01/bundle",
              names: ["mail.example.com", "localhost"],
              status: "failed",
              error: "no issuer could certify mail.example.com, localhost",
            },
          ],
        }),
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/certificates" });
    const list = await screen.findByRole("list", { name: "Certificates" });
    const [mixed, local] = within(list).getAllByRole("listitem") as HTMLElement[];
    expect(within(local as HTMLElement).getByText("Local authority")).toBeInTheDocument();
    for (const source of ["Public authority", "Local authority", "Uploaded"]) {
      expect(within(mixed as HTMLElement).queryByText(source)).toBeNull();
    }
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

  it("names what uses them from one list of each kind, however many there are", async () => {
    const ids = Array.from({ length: 20 }, (_, i) => `site_${String(i + 1).padStart(2, "0")}`);
    let first = "shop1";
    const asked: URL[] = [];
    const heard = (route: Route) => (request: Request) => {
      asked.push(new URL(request.url));
      return route(request);
    };
    const api = fakeApi({
      ...shell,
      "GET /api/v1/web/sites": heard(() =>
        json({
          items: ids.map((id, i) =>
            named(id, "web.site", { name: i === 0 ? first : `shop${i + 1}` }),
          ),
        }),
      ),
      // Where a site at a time would be asked for.
      ...Object.fromEntries(
        ids.map((id) => [
          `GET /api/v1/web/sites/${id}`,
          heard(() => json(resource(id, "web.site", { name: id }))),
        ]),
      ),
      "GET /api/v1/edge/certificates": () =>
        json({
          certificates: ids.map((id, i) => ({
            subject: `shop${i + 1}.example.com`,
            names: [`shop${i + 1}.example.com`, `www.shop${i + 1}.example.com`],
            source: "acme",
            status: "valid",
            notAfter: inDays(60),
            owners: [id],
          })),
        }),
    });
    const { live, sources } = fakeLive();
    renderShell({
      modules: [],
      messages: shellMessages,
      api,
      live,
      path: "/settings/certificates",
    });
    expect(await screen.findByRole("link", { name: "shop20" })).toHaveAttribute(
      "href",
      "/web/sites/site_20",
    );
    expect(screen.getByRole("link", { name: "shop1" })).toBeInTheDocument();
    // The sites' list, with only the field that names them.
    expect(asked.map((url) => url.pathname)).toEqual(["/api/v1/web/sites"]);
    expect(asked[0]?.searchParams.get("fields")).toBe("id,spec.name");

    const stream = sources.find((s) => s.url === "/api/v1/resources/stream");
    expect(stream).toBeDefined();
    act(() => stream?.open());
    // What the sites' reconcilers report renames none of them.
    act(() => {
      for (const id of ids) {
        stream?.emit("notice", { op: "status", id, kind: "web.site", phase: "ready" });
      }
    });
    await act(() => new Promise((resolve) => setTimeout(resolve, 400)));
    expect(asked).toHaveLength(1);
    // A site renamed is named anew, from the list read once more.
    first = "boutique";
    act(() =>
      stream?.emit("notice", { op: "updated", id: "site_01", kind: "web.site", phase: "ready" }),
    );
    expect(await screen.findByRole("link", { name: "boutique" })).toHaveAttribute(
      "href",
      "/web/sites/site_01",
    );
    expect(asked).toHaveLength(2);
    // Notices that may have been missed read the list once, not once for
    // each site named.
    act(() => stream?.emit("resync", {}));
    await waitFor(() => expect(asked).toHaveLength(3));
    await act(() => new Promise((resolve) => setTimeout(resolve, 400)));
    expect(asked.map((url) => url.pathname)).toEqual([
      "/api/v1/web/sites",
      "/api/v1/web/sites",
      "/api/v1/web/sites",
    ]);
  });

  it("keeps the IDs of what the person may not list", async () => {
    const api = fakeApi({
      ...shell,
      "GET /api/v1/web/certificates": () =>
        json({ type: "about:blank", status: 403, code: "core.forbidden" }, 403),
      "GET /api/v1/edge/certificates": () => json({ certificates }),
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/certificates" });
    const list = await screen.findByRole("list", { name: "Certificates" });
    const upload = within(list).getAllByRole("listitem")[1] as HTMLElement;
    expect(await within(upload).findByText("cert_01")).toBeInTheDocument();
    expect(within(upload).queryByRole("link", { name: "Old wildcard" })).toBeNull();
    // What they may list is named all the same.
    expect(await within(list).findByRole("link", { name: "shop" })).toBeInTheDocument();
  });
});
