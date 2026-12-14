import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { shellMessages } from "@/lib/i18n";
import { axeTimeout, axeViolations } from "@/test/axe";
import { fakeApi, json, renderShell } from "@/test/render";
import { siteKind } from "@/test/resources";

const shell = {
  "GET /api/v1/jobs": () => json({ jobs: [] }),
  "GET /api/v1/events": () => json({ events: [] }),
  "GET /api/v1/kinds": () => json({ kinds: [] }),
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
    expect(within(rows[1] as HTMLElement).getByText("Uploaded")).toBeInTheDocument();
    expect(within(rows[1] as HTMLElement).getByText("cert_01")).toBeInTheDocument();
    // Only what the edge keeps itself can be renewed here.
    expect(within(rows[1] as HTMLElement).queryByRole("button")).toBeNull();
    expect(within(failed).queryByRole("button", { name: /^Renew now/ })).toBeNull();
    const shop = rows[2] as HTMLElement;
    expect(within(shop).getByText("Public authority")).toBeInTheDocument();
    expect(within(shop).getByText("site_01")).toBeInTheDocument();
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

  it("names what uses a certificate, the panel among them", async () => {
    const api = fakeApi({
      ...shell,
      "GET /api/v1/kinds": () => json({ kinds: [siteKind] }),
      "GET /api/v1/web/sites/site_01": () =>
        json({
          id: "site_01",
          kind: "web.site",
          scope: { level: "account", id: "acct_01" },
          spec: { domain: "shop.example.com" },
        }),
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
              owners: ["site_01", "site_02"],
            },
          ],
        }),
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/certificates" });
    const list = await screen.findByRole("list", { name: "Certificates" });
    const [row] = within(list).getAllByRole("listitem") as HTMLElement[];
    const users = within(row as HTMLElement);
    expect(users.getByText("The panel")).toBeInTheDocument();
    expect(users.queryByText(/^panel_/)).toBeNull();
    // A site by its name, as a link to it; one the panel can't read by its ID.
    const site = await users.findByRole("link", { name: "shop.example.com" });
    expect(site).toHaveAttribute("href", "/web/sites/site_01");
    expect(users.getByRole("link", { name: "site_02" })).toHaveAttribute(
      "href",
      "/web/sites/site_02",
    );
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

  it("says when the edge has none yet", async () => {
    const api = fakeApi({
      ...shell,
      "GET /api/v1/edge/certificates": () => json({ certificates: [] }),
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/settings/certificates" });
    expect(await screen.findByText("No certificates yet")).toBeInTheDocument();
  });
});
