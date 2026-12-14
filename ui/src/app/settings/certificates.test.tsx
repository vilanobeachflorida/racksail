import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { shellMessages } from "@/lib/i18n";
import { axeTimeout, axeViolations } from "@/test/axe";
import { fakeApi, fakeLive, json, renderShell } from "@/test/render";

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
    expect(within(rows[1] as HTMLElement).getByText("Uploaded")).toBeInTheDocument();
    expect(within(rows[1] as HTMLElement).getByText("cert_01")).toBeInTheDocument();
    // Only what the edge keeps itself can be renewed here.
    expect(within(rows[1] as HTMLElement).queryByRole("button")).toBeNull();
    expect(within(rows[0] as HTMLElement).queryByRole("button")).toBeNull();
    const shop = rows[2] as HTMLElement;
    expect(within(shop).getByText("Public authority")).toBeInTheDocument();
    expect(within(shop).getByText("site_01")).toBeInTheDocument();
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
