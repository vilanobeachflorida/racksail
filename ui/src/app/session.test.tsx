import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Globe, Plus, Signpost, Sparkles } from "lucide-react";
import { describe, expect, it, vi } from "vitest";
import { horizontalLogo } from "@/design/brand";
import { keepTerminal, keptTerminal } from "@/design/components/terminal/kept";
import { builtinTheme } from "@/design/theme/spec";
import type { PanelSession } from "@/lib/api/session";
import { permits, sessionModuleStates, themeFileURL } from "@/lib/api/session";
import { pseudoMessage } from "@/lib/pseudo";
import type { ModuleUI } from "@/modules/types";
import { fakeApi, fakeLive, json, renderApp, testQueryClient } from "@/test/render";
import { defaultGeneral, generalKey } from "./general";

// The bundled modules don't add navigation yet, so these stand in for
// them, with the bundled modules' own messages.
const testModules: ModuleUI[] = [
  {
    id: "web",
    name: { id: "web.name" },
    description: { id: "web.description" },
    icon: Globe,
    nav: [
      { id: "sites", label: { id: "web.name" }, icon: Globe, to: "/", permission: "web.site.read" },
    ],
    commands: [
      {
        id: "new-site",
        label: { id: "web.new.title" },
        icon: Plus,
        permission: "web.site.create",
        start: true,
        run: () => {},
      },
    ],
  },
  {
    id: "dns",
    name: { id: "dns.name" },
    description: { id: "dns.description" },
    icon: Signpost,
    nav: [{ id: "zones", label: { id: "dns.name" }, icon: Signpost, to: "/" }],
  },
  {
    id: "ai",
    name: { id: "ai.name" },
    description: { id: "ai.description" },
    icon: Sparkles,
    assistant: { panel: async () => ({ default: () => <p>Ask away</p> }) },
  },
];

vi.mock("@/modules/registry", async (original) => ({
  ...(await original<typeof import("@/modules/registry")>()),
  loadModules: async () => testModules,
}));

const server = builtinTheme("racksail");
server.id = "acme";
server.name = "Acme";
server.tokens.light.brand = "#5B21B6";
server.assets = { logoLight: "logo light.svg" };

const session: PanelSession = {
  user: { id: "user_1", name: "Ana" },
  permissions: ["*.read"],
  modules: { web: "on", dns: "off", ai: "off" },
  theme: {
    server,
    files: { server: "/api/v1/themes/acme/files/" },
    brandName: "Acme Hosting",
    customCSS: "/api/v1/themes/custom.css",
  },
  preferences: { mode: "dark", density: "compact" },
};

function panel(answers: {
  session?: () => Response;
  preferences?: (r: Request) => Response;
  signInOptions?: () => Response;
}) {
  return fakeApi({
    "GET /api/v1/health": () => json({ status: "ok", checks: [] }),
    "GET /api/v1/version": () =>
      json({
        version: "1.2.3",
        channel: "stable",
        goVersion: "go1.27",
        os: "linux",
        arch: "arm64",
      }),
    "GET /api/v1/jobs": () => json({ jobs: [] }),
    "GET /api/v1/events": () => json({ events: [] }),
    ...(answers.session ? { "GET /api/v1/session": answers.session } : {}),
    ...(answers.preferences ? { "PUT /api/v1/session/preferences": answers.preferences } : {}),
    ...(answers.signInOptions ? { "GET /api/v1/auth/options": answers.signInOptions } : {}),
  });
}

describe("the session", () => {
  it("decides which modules show, what the person may do and how the panel looks", async () => {
    const saved: unknown[] = [];
    renderApp(
      panel({
        session: () => json(session),
        preferences: (r) => {
          void r.json().then((body) => saved.push(body));
          return new Response(null, { status: 204 });
        },
      }),
    );
    const nav = await screen.findByRole("navigation", { name: "Main" });
    // web is on and readable; dns is off.
    expect(within(nav).getByRole("link", { name: "Web hosting" })).toBeInTheDocument();
    expect(within(nav).queryByRole("link", { name: "DNS" })).not.toBeInTheDocument();
    // The assistant module is off, so there's no assistant.
    expect(screen.queryByRole("button", { name: /assistant/i })).not.toBeInTheDocument();
    // Reading doesn't allow creating, so the module's command isn't offered.
    const actions = await screen.findByRole("region", { name: "Quick actions" });
    expect(within(actions).queryByRole("button", { name: "Add a site" })).not.toBeInTheDocument();

    // The server's theme, logo, name and custom CSS apply.
    const home = screen.getByRole("link", { name: "Acme Hosting" });
    expect(home.querySelector("img")?.getAttribute("src")).toBe(
      "/api/v1/themes/acme/files/logo%20light.svg",
    );
    await waitFor(() =>
      expect(document.head.querySelector("style[data-rs-theme-layer]")?.textContent).toContain(
        "--rs-brand: #5B21B6;",
      ),
    );
    expect(document.head.querySelector("link[data-rs-custom]")?.getAttribute("href")).toBe(
      "/api/v1/themes/custom.css",
    );

    // The account's preferences replace the browser's, and changes go back.
    await waitFor(() => expect(document.documentElement).toHaveAttribute("data-theme", "dark"));
    expect(document.documentElement).toHaveAttribute("data-density", "compact");
    await userEvent.click(screen.getByRole("button", { name: "Appearance" }));
    await userEvent.click(await screen.findByRole("menuitemradio", { name: "Light" }));
    await waitFor(() => expect(saved).toEqual([expect.objectContaining({ mode: "light" })]));
    expect(document.documentElement).toHaveAttribute("data-theme", "light");
  });

  it("follows modules turned on or off anywhere, once the change has applied", async () => {
    const { live, sources } = fakeLive();
    let states = session.modules;
    let reads = 0;
    renderApp(
      panel({
        session: () => {
          reads++;
          return json({ ...session, modules: states });
        },
      }),
      "/",
      { live },
    );
    const nav = await screen.findByRole("navigation", { name: "Main" });
    expect(within(nav).queryByRole("link", { name: "DNS" })).not.toBeInTheDocument();
    const before = reads;

    // Someone turns DNS on, through a profile, another tab or the API.
    states = { ...states, dns: "on" };
    const stream = await waitFor(() => {
      const found = sources.find((s) => s.url === "/api/v1/events/stream");
      expect(found).toBeDefined();
      return found;
    });
    act(() =>
      stream?.emit("event", {
        id: "evt_1",
        type: "core.module.turned_on",
        kind: "core.module",
        subject: "dns",
        time: new Date().toISOString(),
        severity: "notice",
        scope: { level: "server" },
        message: "Turned on DNS",
      }),
    );
    expect(await within(nav).findByRole("link", { name: "DNS" })).toBeInTheDocument();
    expect(reads).toBeGreaterThan(before);

    // Events about anything else leave the session alone.
    const after = reads;
    act(() =>
      stream?.emit("event", {
        id: "evt_2",
        type: "web.site.created",
        kind: "web.site",
        time: new Date().toISOString(),
        severity: "info",
        scope: { level: "account", id: "acct_1" },
        message: "Created the site example.com",
      }),
    );
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(reads).toBe(after);
  });

  it("says when preferences couldn't be kept with the account", async () => {
    renderApp(
      panel({
        session: () => json({ ...session, preferences: null }),
        preferences: () =>
          json(
            {
              type: "about:blank",
              status: 503,
              code: "core.unavailable",
              params: { what: "The panel" },
            },
            503,
          ),
      }),
    );
    await userEvent.click(await screen.findByRole("button", { name: "Appearance" }));
    await userEvent.click(await screen.findByRole("menuitemradio", { name: "Dark" }));
    expect(
      await screen.findByText(/apply in this browser, but they couldn't be kept with your account/),
    ).toBeInTheDocument();
    expect(document.documentElement).toHaveAttribute("data-theme", "dark");
  });

  it("runs without one when the panel doesn't serve sessions", async () => {
    renderApp(panel({}));
    const nav = await screen.findByRole("navigation", { name: "Main" });
    expect(within(nav).getByRole("link", { name: "DNS" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Racksail" })).toBeInTheDocument();
    // Everything is allowed, so the module's command is offered.
    const actions = await screen.findByRole("region", { name: "Quick actions" });
    expect(await within(actions).findByRole("button", { name: "Add a site" })).toBeInTheDocument();
  });

  it("asks to sign in when the person isn't", async () => {
    renderApp(
      panel({
        session: () =>
          json({ type: "about:blank", status: 401, code: "core.unauthenticated" }, 401),
        signInOptions: () => json({ setupRequired: false, passkeys: false, providers: [] }),
      }),
    );
    expect(await screen.findByRole("heading", { name: "Sign in" })).toBeInTheDocument();
    expect(await screen.findByLabelText("Username")).toBeInTheDocument();
    expect(screen.queryByRole("navigation", { name: "Main" })).not.toBeInTheDocument();
    // Racksail's logo on every width, drawn rather than the name typed.
    const logos = document.querySelectorAll(`svg[viewBox="${horizontalLogo.viewBox}"]`);
    expect(logos).toHaveLength(1);
    expect(logos[0]).not.toHaveClass("hidden");
    expect(screen.queryByText("Racksail")).not.toBeInTheDocument();
  });

  it("ends the terminals its person left running, but no sooner", async () => {
    const out = () => json({ type: "about:blank", status: 401, code: "core.unauthenticated" }, 401);
    let answer = () => json(session);
    const queryClient = testQueryClient();
    renderApp(
      panel({
        session: () => answer(),
        signInOptions: () => json({ setupRequired: false, passkeys: false, providers: [] }),
      }),
      "/",
      { queryClient },
    );
    const read = () =>
      act(() => queryClient.refetchQueries({ queryKey: ["session"], exact: true }));
    const close = vi.fn();
    await screen.findByRole("navigation", { name: "Main" });
    keepTerminal("a", { close });
    // The same person's session, read again.
    answer = () => json({ ...session, permissions: ["*"] });
    await read();
    expect(close).not.toHaveBeenCalled();
    // Someone else, signed in from another tab.
    answer = () => json({ ...session, user: { id: "user_2", name: "Ben" } });
    await read();
    await waitFor(() => expect(close).toHaveBeenCalledTimes(1));
    expect(keptTerminal("a")).toBeUndefined();
    // Nobody any more.
    keepTerminal("b", { close });
    answer = out;
    await read();
    await waitFor(() => expect(close).toHaveBeenCalledTimes(2));
  });

  it("signs in wearing the theme of the address the panel was opened at", async () => {
    const reseller = builtinTheme("racksail");
    reseller.id = "shop";
    reseller.name = "Shop";
    reseller.tokens.light.brand = "#0F766E";
    renderApp(
      panel({
        session: () =>
          json({ type: "about:blank", status: 401, code: "core.unauthenticated" }, 401),
        signInOptions: () =>
          json({
            setupRequired: false,
            passkeys: true,
            providers: [],
            theme: {
              server,
              reseller,
              files: { reseller: "/api/v1/themes/shop/files/" },
              brandName: "Shop Co",
            },
          }),
      }),
    );
    expect(await screen.findByRole("heading", { name: "Sign in" })).toBeInTheDocument();
    // The reseller's name, never the server's or Racksail's, names the panel.
    expect(await screen.findByText("Shop Co")).toBeInTheDocument();
    await waitFor(() => expect(document.title).toBe("Shop Co"));
    await waitFor(() =>
      expect(document.head.querySelector("style[data-rs-theme-layer]")?.textContent).toContain(
        "--rs-brand: #0F766E;",
      ),
    );
  });
});

describe("preferences kept with the account", () => {
  /** A panel that keeps what's sent as the person's preferences. */
  function keeping(preferences: PanelSession["preferences"], user = session.user) {
    const saved: unknown[] = [];
    const api = panel({
      session: () => json({ ...session, user, preferences }),
      preferences: (r) => {
        void r.json().then((body) => saved.push(body));
        return new Response(null, { status: 204 });
      },
    });
    return { api, saved };
  }

  it("bring the general ones to this browser, and keep changes to them", async () => {
    window.localStorage.setItem(
      generalKey,
      JSON.stringify({ ...defaultGeneral, timeZone: "Asia/Tokyo" }),
    );
    const { api, saved } = keeping({
      mode: "dark",
      timeZone: "Europe/Lisbon",
      hourCycle: "h23",
      letterShortcuts: false,
      rememberRecent: true,
    });
    renderApp(api, "/settings/general");
    expect(
      await screen.findByRole("button", { name: "Time zone Europe/Lisbon" }),
    ).toBeInTheDocument();
    expect(screen.getByRole("radio", { name: "24-hour (15:45)" })).toBeChecked();
    const letters = screen.getByRole("switch", { name: "Use single-key shortcuts" });
    expect(letters).not.toBeChecked();
    expect(
      screen.getByText("How the panel works for you, in every browser you sign in on."),
    ).toBeInTheDocument();
    // This browser remembers them for the next visit, before the session comes.
    expect(JSON.parse(window.localStorage.getItem(generalKey) ?? "{}")).toMatchObject({
      timeZone: "Europe/Lisbon",
      letterShortcuts: false,
    });

    // A change keeps every preference the account keeps, the appearance's
    // included, as it keeps them as one, with what the change changed.
    await userEvent.click(letters);
    await waitFor(() =>
      expect(saved).toEqual([
        {
          mode: "dark",
          timeZone: "Europe/Lisbon",
          hourCycle: "h23",
          letterShortcuts: true,
          rememberRecent: true,
        },
      ]),
    );
  });

  it("keep the general ones as they are when the appearance changes", async () => {
    const { api, saved } = keeping({ mode: "dark", letterShortcuts: false, rememberRecent: true });
    renderApp(api, "/");
    await userEvent.click(await screen.findByRole("button", { name: "Appearance" }));
    await userEvent.click(await screen.findByRole("menuitemradio", { name: "Light" }));
    await waitFor(() =>
      expect(saved).toEqual([{ mode: "light", letterShortcuts: false, rememberRecent: true }]),
    );
    // Following the browser's time zone and the language's clock is the
    // same as not keeping them.
    expect(saved[0]).not.toHaveProperty("timeZone");
    expect(saved[0]).not.toHaveProperty("hourCycle");
  });

  it("don't put back what another browser changed since this one started", async () => {
    // Another browser turns dark mode off after this one read the session.
    let kept: PanelSession["preferences"] = { mode: "dark", timeZone: "Europe/Lisbon" };
    const saved: unknown[] = [];
    const api = panel({
      session: () => {
        const answer = json({ ...session, preferences: kept });
        kept = { mode: "light", timeZone: "Europe/Lisbon" };
        return answer;
      },
      preferences: (r) => {
        void r.json().then((body) => saved.push(body));
        return new Response(null, { status: 204 });
      },
    });
    renderApp(api, "/settings/general");
    await userEvent.click(await screen.findByRole("radio", { name: "24-hour (15:45)" }));
    await waitFor(() =>
      expect(saved).toEqual([{ mode: "light", timeZone: "Europe/Lisbon", hourCycle: "h23" }]),
    );
  });

  it("keep a time zone this browser doesn't know as the account has it", async () => {
    const { api, saved } = keeping({ timeZone: "Mars/Olympus", letterShortcuts: false });
    renderApp(api, "/settings/general");
    await userEvent.click(await screen.findByRole("switch", { name: "Use single-key shortcuts" }));
    await waitFor(() =>
      expect(saved).toEqual([{ timeZone: "Mars/Olympus", letterShortcuts: true }]),
    );
  });

  it("leave this browser's general ones alone while the account has none", async () => {
    window.localStorage.setItem(
      generalKey,
      JSON.stringify({ ...defaultGeneral, timeZone: "Asia/Tokyo" }),
    );
    const { api } = keeping({ mode: "dark" });
    renderApp(api, "/settings/general");
    expect(await screen.findByRole("button", { name: "Time zone Asia/Tokyo" })).toBeInTheDocument();
    await waitFor(() => expect(document.documentElement).toHaveAttribute("data-theme", "dark"));
    expect(screen.getByRole("button", { name: "Time zone Asia/Tokyo" })).toBeInTheDocument();
  });

  it("say where the appearance settings stay", async () => {
    const { api } = keeping({ mode: "dark" });
    const { unmount } = renderApp(api, "/settings/appearance");
    expect(
      await screen.findByText(
        "How the panel looks for you. These settings follow you to every browser you sign in on.",
      ),
    ).toBeInTheDocument();
    unmount();
    renderApp(panel({}), "/settings/appearance");
    expect(
      await screen.findByText(
        "How the panel looks on this device. These settings stay in this browser.",
      ),
    ).toBeInTheDocument();
  });

  it("show the profile's language unless this browser chose one of its own", async () => {
    const { api } = keeping(null, { ...session.user, locale: "en-XA" });
    const { unmount } = renderApp(api, "/settings/general", { locale: undefined });
    expect(
      await screen.findByRole("heading", { level: 1, name: pseudoMessage("General", "en-XA") }),
    ).toBeInTheDocument();
    expect(document.documentElement.lang).toBe("en-XA");
    unmount();

    window.localStorage.setItem("racksail.locale", "en");
    renderApp(api, "/settings/general", { locale: undefined });
    expect(await screen.findByRole("heading", { level: 1, name: "General" })).toBeInTheDocument();
    expect(document.documentElement.lang).toBe("en");
  });

  it("offer the profile's language where a browser would otherwise follow its own", async () => {
    const user = userEvent.setup();
    const { api } = keeping(null, { ...session.user, locale: "en-GB" });
    renderApp(api, "/settings/general", { locale: undefined });
    const language = await screen.findByRole("combobox", { name: "Language" });
    expect(language).toHaveTextContent("As in your profile (English)");
    await user.click(language);
    expect(
      await screen.findByRole("option", { name: "As in your profile (English)" }),
    ).toBeInTheDocument();
  });
});

describe("session helpers", () => {
  it("match permissions as roles grant them", () => {
    expect(permits(["*"], "web.site.delete")).toBe(true);
    expect(permits(["*.read"], "web.site.read")).toBe(true);
    expect(permits(["*.read"], "web.site.create")).toBe(false);
    expect(permits(["web.site.*"], "web.site.deploy")).toBe(true);
    expect(permits(["web.site.read"], "web.site.reader")).toBe(false);
    expect(permits(["*"], "core.impersonate")).toBe(false);
    expect(permits(["*", "core.impersonate"], "core.impersonate")).toBe(true);
    expect(permits([], "web.site.read")).toBe(false);
  });

  it("keep only bundled modules' states and build file URLs", () => {
    expect(sessionModuleStates({ ...session, modules: { web: "active", nope: "on" } })).toEqual({
      web: "active",
    });
    expect(themeFileURL("/files", "fonts/a b.woff2")).toBe("/files/fonts/a%20b.woff2");
    expect(themeFileURL("/files/", "logo.svg")).toBe("/files/logo.svg");
  });
});
