import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { shellMessages } from "@/lib/i18n";
import { axeTimeout, axeViolations } from "@/test/axe";
import { fakeApi, json, renderShell } from "@/test/render";
import { mayWarn, thisDevice } from "./device";

const authority = {
  state: "valid",
  name: "Racksail on harbour (2026-12-28)",
  fingerprint: "AB:CD:EF",
  notBefore: "2026-12-26T12:04:05Z",
  notAfter: "2036-12-26T12:04:05Z",
  names: ["localhost", "harbour.lan", "192.168.1.20"],
  panel: true,
};

type Route = (request: Request) => Response;

const shell: Record<string, Route> = {
  "GET /api/v1/jobs": () => json({ jobs: [] }),
  "GET /api/v1/events": () => json({ events: [] }),
  "GET /api/v1/kinds": () => json({ kinds: [] }),
  "GET /api/v1/edge/certificates": () => json({ certificates: [] }),
};

function openPage(routes: Record<string, Route>, can?: (permission: string) => boolean) {
  return renderShell({
    modules: [],
    messages: shellMessages,
    api: fakeApi({ ...shell, ...routes }),
    path: "/settings/certificates",
    ...(can ? { can } : {}),
  });
}

describe("where a browser may warn", () => {
  it.each([
    ["https:", "192.168.1.20", true],
    ["https:", "[fd00::20]", true],
    ["https:", "harbour", true],
    ["https:", "harbour.local", true],
    ["https:", "nas.home.arpa", true],
    ["https:", "panel.example.com", false],
    ["https:", "local.example.com", false],
    ["http:", "192.168.1.20", false],
  ])("%s//%s: %s", (protocol, hostname, warns) => {
    expect(mayWarn({ protocol, hostname })).toBe(warns);
  });
});

describe("the device someone is at", () => {
  it.each([
    ["mac", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/159", 0],
    ["iphone", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15", 5],
    ["iphone", "Mozilla/5.0 (iPhone; CPU iPhone OS 26_2 like Mac OS X) AppleWebKit/605.1.15", 5],
    ["android", "Mozilla/5.0 (Linux; Android 16; Pixel 9) AppleWebKit/537.36 Chrome/159", 5],
    ["windows", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/159", 0],
    ["firefox", "Mozilla/5.0 (X11; Linux x86_64; rv:146.0) Gecko/20100101 Firefox/146.0", 0],
    ["linux", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/159", 0],
  ])("is %s with %s", (device, userAgent, maxTouchPoints) => {
    expect(thisDevice({ userAgent, maxTouchPoints })).toBe(device);
  });
});

describe("the server's own certificate", () => {
  it("is there to download, with the steps for each device", {
    timeout: axeTimeout(1),
  }, async () => {
    const user = userEvent.setup();
    const { container } = openPage({ "GET /api/v1/edge/authority": () => json(authority) });
    const card = await screen.findByRole("region", { name: "Open the panel without a warning" });
    const link = within(card).getByRole("link", { name: "Download the certificate" });
    // A phone only offers to trust a file it isn't told to keep.
    expect(link).toHaveAttribute("href", "/api/v1/edge/authority/file");
    expect(link).not.toHaveAttribute("download");
    expect(within(card).queryByRole("list")).toBeNull();
    link.addEventListener("click", (event) => event.preventDefault());
    await user.click(link);
    const guide = await within(card).findByRole("list");
    await user.click(within(card).getByRole("combobox", { name: "Device" }));
    await user.click(await screen.findByRole("option", { name: "iPhone or iPad" }));
    await waitFor(() =>
      expect(guide).toHaveTextContent(
        "Certificate Trust Settings, and turn on “Racksail on harbour (2026-12-28)”",
      ),
    );
    expect(within(card).getByText("racksail certificate authority")).toBeInTheDocument();
    await user.click(within(card).getByRole("combobox", { name: "Device" }));
    await user.click(await screen.findByRole("option", { name: "Linux" }));
    expect(within(card).getByText("chrome://certificate-manager")).toBeInTheDocument();
    await user.click(within(card).getByRole("button", { name: "Details" }));
    expect(within(card).getByText("localhost, harbour.lan, 192.168.1.20")).toBeInTheDocument();
    expect(within(card).getByText("AB:CD:EF")).toBeInTheDocument();
    expect(await axeViolations(container)).toEqual([]);
  });

  it("is made anew once someone knows what that means", async () => {
    const user = userEvent.setup();
    let made = 0;
    openPage({
      "GET /api/v1/edge/authority": () =>
        json({ ...authority, uncovered: ["panel.example.com", "203.0.113.10"] }),
      "POST /api/v1/edge/authority/replace": () => {
        made++;
        return json({ ...authority, name: "Racksail on pier" });
      },
    });
    const card = await screen.findByRole("region", { name: "Open the panel without a warning" });
    expect(
      within(card).getByText("Browsers still warn at panel.example.com and 203.0.113.10"),
    ).toBeInTheDocument();
    await user.click(within(card).getByRole("button", { name: "Make a new one" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Make a new certificate?" });
    expect(made).toBe(0);
    await user.click(within(dialog).getByRole("button", { name: "Make a new one" }));
    await waitFor(() => expect(within(card).queryByText(/Browsers still warn/)).toBeNull());
    expect(made).toBe(1);
    await user.click(within(card).getByRole("button", { name: "Details" }));
    expect(within(card).getByText("Racksail on pier")).toBeInTheDocument();
  });

  it.each([
    ["early", "This certificate isn't valid before December 26, 2026"],
    ["ending", "This certificate runs out on December 26, 2036"],
    ["ended", "This certificate ran out on December 26, 2036"],
  ])("says so when it is %s", async (state, title) => {
    openPage({ "GET /api/v1/edge/authority": () => json({ ...authority, state }) });
    const card = await screen.findByRole("region", { name: "Open the panel without a warning" });
    expect(within(card).getByText(title)).toBeInTheDocument();
    expect(within(card).getByRole("link", { name: "Download the certificate" })).toBeVisible();
  });

  it("can be made anew when the panel can't read it", async () => {
    const user = userEvent.setup();
    openPage({
      "GET /api/v1/edge/authority": () => json({ state: "unreadable", panel: true }),
      "POST /api/v1/edge/authority/replace": () => json(authority),
    });
    const card = await screen.findByRole("region", { name: "Open the panel without a warning" });
    expect(
      within(card).getByText("The panel can't read the server's certificate"),
    ).toBeInTheDocument();
    expect(within(card).queryByRole("link", { name: "Download the certificate" })).toBeNull();
    expect(within(card).queryByRole("button", { name: "Details" })).toBeNull();
    await user.click(within(card).getByRole("button", { name: "Make a new one" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Make a new certificate?" });
    await user.click(within(dialog).getByRole("button", { name: "Make a new one" }));
    expect(
      await within(card).findByRole("link", { name: "Download the certificate" }),
    ).toBeVisible();
    expect(within(card).queryByText("The panel can't read the server's certificate")).toBeNull();
  });

  it("isn't made anew by people who may only look", async () => {
    openPage(
      { "GET /api/v1/edge/authority": () => json(authority) },
      (permission) => permission !== "core.certificate.replace",
    );
    const card = await screen.findByRole("region", { name: "Open the panel without a warning" });
    expect(within(card).queryByRole("button", { name: "Make a new one" })).toBeNull();
  });

  it("isn't offered by a server that has none", async () => {
    openPage({
      "GET /api/v1/edge/authority": () =>
        json({ type: "about:blank", status: 404, code: "edge.no_authority", title: "None" }, 404),
    });
    expect(await screen.findByText("No certificates yet")).toBeInTheDocument();
    await waitFor(() => expect(document.querySelector("[aria-busy=true]")).toBeNull());
    expect(screen.queryByText("Open the panel without a warning")).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
  });
});
