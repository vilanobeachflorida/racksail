import { parse } from "@formatjs/icu-messageformat-parser";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createIntl, type MessageDescriptor } from "react-intl";
import { describe, expect, it } from "vitest";
import type { Kind } from "@/app/screens/resources/kinds";
import { loadMessages, shellMessages } from "@/lib/i18n";
import { pseudoMessage } from "@/lib/pseudo";
import type { InboxItemView } from "@/modules/types";
import { fakeApi, json, renderShell, renderWithProviders } from "@/test/render";
import { changeSet, webhookKind } from "@/test/resources";
import { allPages, type Customer, type Plan, type UsageLine } from "./api";
import { dailyValues, perOf, UsageList } from "./components";
import hosting from "./index";
import messagesEntry from "./messages/en.json";
import messagesRest from "./messages/rest/en.json";
import screenMessages from "./messages/screens/en.json";
import { slugFrom } from "./open-account";
import hostingRest from "./rest";
import { plansFor } from "./screens/customer-edit";
import { worstLine } from "./screens/customers";
import { codeFrom, fromInput, toInput, withMeterAction } from "./screens/plan";
import { words } from "./screens/reseller-edit";
import EmailSettings, { emailTemplates, unknownVariables } from "./settings/emails";
import AccountTab from "./tabs/account";
import { loadHostingWords } from "./words";

const messages = { ...messagesEntry, ...messagesRest };

const catalog: Record<string, string> = messages;
const screenCatalog: Record<string, string> = screenMessages;
// The shell's words; the module's screens load their own as they would in the panel.
const allMessages = { ...shellMessages, ...catalog };
const gib = 1024 ** 3;
const now = "2026-10-19T12:00:00Z";

function line(
  meter: string,
  title: string,
  value: number,
  limit: number,
  unit: UsageLine["unit"] = "count",
): UsageLine {
  const percent = Math.round((value / limit) * 100);
  return {
    meter,
    title,
    unit,
    value,
    limit,
    percent,
    level: percent >= 100 ? "over" : percent >= 80 ? "warning" : "ok",
  };
}

function customer(
  id: string,
  account: string,
  spec: Partial<Customer["spec"]>,
  status: Customer["status"],
): Customer {
  return {
    id,
    kind: "hosting.customer",
    scope: { level: "account", id: account },
    spec: { plan: "plan_starter", ...spec },
    status: { phase: "ready", ...status },
    createdAt: now,
    updatedAt: now,
    generation: 1,
    revision: 1,
  };
}

const customers: Customer[] = [
  customer(
    "cust_acme",
    "acct_acme",
    {},
    {
      plan: { name: "Starter" },
      usage: [
        line("hosting.disk", "Disk space", 9.2 * gib, 10 * gib, "bytes"),
        line("web.sites", "Sites", 2, 5),
      ],
    },
  ),
  customer(
    "cust_bolt",
    "acct_bolt",
    { state: "suspended", suspension: { reason: "billing" } },
    { plan: { name: "Starter" }, state: "suspended", suspendedAt: now, usage: [] },
  ),
  customer(
    "cust_dash",
    "acct_dash",
    { throttle: { automatic: true, meter: "hosting.bandwidth" } },
    { plan: { name: "Starter" }, throttled: true, throttledAt: now, usage: [] },
  ),
  customer(
    "cust_core",
    "acct_core",
    { plan: "plan_business", throttle: { reason: "Too many processes" } },
    {
      plan: { name: "Business" },
      throttled: true,
      throttledAt: now,
      usage: [line("mail.sent", "Emails sent", 120, 100, "per-hour")],
    },
  ),
];

const account = (id: string, name: string, slug: string) => ({
  id,
  kind: "core.account",
  scope: { level: "server" },
  spec: { name, slug },
  createdAt: now,
  updatedAt: now,
  generation: 1,
  revision: 1,
});

type Route = (request: Request) => Response | Promise<Response>;

function panel(more: Record<string, Route> = {}) {
  // A test's own answers take the place of these.
  return fakeApi({
    "GET /api/v1/hosting/customers": () => json({ items: customers }),
    "GET /api/v1/core/accounts": () =>
      json({
        items: [
          account("acct_acme", "Acme", "acme"),
          account("acct_bolt", "Bolt", "bolt"),
          account("acct_core", "Core", "core"),
          account("acct_dash", "Dash", "dash"),
        ],
      }),
    "GET /api/v1/hosting/plans": () => json({ items: [] }),
    "GET /api/v1/hosting/overview": () =>
      json({
        accounts: 3,
        active: 2,
        suspended: 1,
        terminated: 0,
        overLimit: 1,
        warning: 1,
        throttled: 1,
      }),
    ...more,
  });
}

function show(path: string) {
  return renderShell({ modules: [hosting], messages: allMessages, path, api: panel() });
}

describe("the hosting module's entry", () => {
  it("names only messages its catalog has", () => {
    const ids: (MessageDescriptor | undefined)[] = [
      hosting.name,
      hostingRest.description,
      ...(hosting.nav ?? []).map((n) => n.label),
      ...(hosting.routes ?? []).map((r) => r.title),
      ...(hosting.homeCards ?? []).map((c) => c.title),
      ...(hostingRest.settings ?? []).flatMap((s) => [s.title, s.description]),
      ...(hostingRest.commands ?? []).map((c) => c.label),
      ...(hostingRest.tabs ?? []).map((t) => t.title),
      ...(hostingRest.assistantHints ?? []).flatMap((h) => [h.description, ...(h.examples ?? [])]),
    ];
    const item = { source: "hosting", code: "over_limit" } as InboxItemView;
    for (const provider of hostingRest.inbox ?? []) {
      ids.push(...provider.actions(item).map((a) => a.label));
    }
    for (const id of ids) {
      if (id) {
        expect(Object.hasOwn(catalog, id.id as string), String(id.id)).toBe(true);
      }
    }
  });

  it("has commands that go to its own screens", async () => {
    const paths = (hosting.routes ?? []).map((r) =>
      r.path === "/" ? "/hosting" : `/hosting${r.path}`,
    );
    const commands = hostingRest.commands ?? [];
    expect(commands.map((c) => c.id)).toEqual(["open-account", "new-plan", "usage", "suspensions"]);
    for (const c of commands) {
      let to = "";
      await c.run({
        navigate: (path: string) => {
          to = path;
        },
      });
      expect(paths, c.id).toContain(to);
    }
  });

  it("loads every screen, card, page and tab it declares", async () => {
    const parts = [
      ...(hosting.routes ?? []).map((r) => r.screen),
      ...(hosting.homeCards ?? []).map((c) => c.card),
      ...(hostingRest.settings ?? []).map((s) => s.page),
      ...(hostingRest.tabs ?? []).map((t) => t.tab),
    ];
    for (const load of parts) {
      expect((await load()).default).toBeTypeOf("function");
    }
  });

  it("keeps its errors out of the shell, leaving English to the panel's answers", async () => {
    expect(Object.keys(catalog).filter((id) => id.startsWith("error."))).toEqual([]);
    const errors = import.meta.glob<Record<string, string>>("./messages/errors/en.json", {
      eager: true,
      import: "default",
    });
    const english = errors["./messages/errors/en.json"] ?? {};
    expect(english["error.hosting.allocation_full"]).toBeTruthy();
    expect(
      (await loadMessages("en", ["hosting"]))["error.hosting.allocation_full"],
    ).toBeUndefined();
    // A language without a translation of them shows the panel's own
    // answer too, and a pseudo-locale makes them from English.
    expect(
      (await loadMessages("eo", ["hosting"]))["error.hosting.allocation_full"],
    ).toBeUndefined();
    expect((await loadMessages("en-XA", ["hosting"]))["error.hosting.allocation_full"]).toBe(
      pseudoMessage(english["error.hosting.allocation_full"] ?? "", "en-XA"),
    );
  });

  it("words its refusals from numbers, symbols and choices, as the panel's answers do", () => {
    const errors = import.meta.glob<Record<string, string>>("./messages/errors/en.json", {
      eager: true,
      import: "default",
    });
    const intl = createIntl({ locale: "en", messages: errors["./messages/errors/en.json"] ?? {} });
    const say = (code: string, values: Record<string, string | number>) =>
      intl.formatMessage({ id: `error.hosting.${code}` }, values);
    const meter = (key: string, title: string, unit: string) => ({
      reseller: "Brightweb",
      what: "meter",
      meter: key,
      title,
      unit,
    });
    expect(
      say("allocation_full", {
        ...meter("mail_storage", "Mail storage", "bytes"),
        limit: 1.5,
        limitSymbol: "GiB",
        total: 2,
        totalSymbol: "GiB",
      }),
    ).toBe(
      "Brightweb may have up to 1.5 GiB of mail storage across its customers, and this would make it 2 GiB.",
    );
    expect(
      say("allocation_full", {
        ...meter("shop_orders", "orders", "count"),
        limit: 1000,
        total: 1200,
      }),
    ).toBe(
      "Brightweb may have up to 1,000 of orders across its customers, and this would make it 1,200.",
    );
    expect(
      say("allocation_full", { reseller: "Brightweb", what: "accounts", limit: 1, total: 2 }),
    ).toBe("Brightweb may have up to 1 account across its customers, and this would make it 2.");
    expect(
      say("outside_allocation", {
        ...meter("mail_sent", "Sending rate", "per_hour"),
        limit: 100,
        asked: "none",
      }),
    ).toBe("Brightweb may sell up to 100/h of sending rate, and this asks for no limit.");
    expect(
      say("outside_allocation", {
        reseller: "Brightweb",
        what: "memory",
        limit: 2,
        limitSymbol: "GiB",
        asked: 2.5,
        askedSymbol: "GiB",
      }),
    ).toBe("Brightweb may sell up to 2 GiB of memory, and this asks for 2.5 GiB.");
    expect(say("wrong_state", { state: "full_speed", action: "unthrottle" })).toBe(
      "The account is at full speed, so it can't be sped up again.",
    );
    expect(say("account_suspended", { account: "Acme", state: "terminated" })).toBe(
      "The account Acme is terminated, so only its reseller or the server's admins can change it.",
    );
    expect(say("limit_reached", { limit: 5, what: "Sites", meter: "web_sites", count: 5 })).toBe(
      "The account's plan allows 5 of sites, and it has 5. Choose a bigger plan or remove one first.",
    );
    expect(
      say("reseller_not_empty", { reseller: "Brightweb", count: 2, kinds: "Theme: 1, Plan: 1" }),
    ).toBe(
      "Brightweb still has 2 resources of its own (Theme: 1, Plan: 1). Delete them first, or remove the reseller with everything it has.",
    );
  });

  it("has the words of everything the module puts in the inbox", () => {
    for (const code of ["over_limit", "removing", "billing_failing"]) {
      expect(catalog[`hosting.inbox.${code}`], code).toBeTruthy();
    }
    // A limit is named in the panel's words, or as its module calls it.
    const intl = createIntl({ locale: "en", messages: catalog });
    const over = (meter: string, what: string) =>
      intl.formatMessage({ id: "hosting.inbox.over_limit" }, { account: "Acme", meter, what });
    expect(over("hosting_bandwidth", "Bandwidth")).toBe("Acme is over its bandwidth limit");
    expect(over("shop_orders", "Orders")).toBe("Acme is over its Orders limit");
  });

  it("keeps its screens' words apart from the shell's, all valid messages", async () => {
    const ids = Object.keys(screenCatalog);
    expect(ids.filter((id) => !id.startsWith("hosting."))).toEqual([]);
    expect(ids.filter((id) => Object.hasOwn(catalog, id))).toEqual([]);
    const broken: string[] = [];
    for (const [id, text] of Object.entries(screenCatalog)) {
      try {
        parse(text, { requiresOtherClause: true });
      } catch (e) {
        broken.push(`${id}: ${(e as Error).message}`);
      }
    }
    expect(broken).toEqual([]);
    expect(await loadHostingWords("en")).toEqual(screenCatalog);
    // A language without its own words gets English, and a pseudo-locale its own.
    expect(await loadHostingWords("eo")).toEqual(screenCatalog);
    expect((await loadHostingWords("en-XA"))["hosting.cancel"]).not.toBe(
      screenCatalog["hosting.cancel"],
    );
  });
});

describe("the home screen's card", () => {
  it("counts the accounts by state", async () => {
    show("/");
    expect(await screen.findByText("3 hosting accounts, 2 active")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open the customers" })).toHaveAttribute(
      "href",
      "/hosting/customers",
    );
  });

  it("says there are none yet on a new server, and offers opening the first", async () => {
    renderShell({
      modules: [hosting],
      messages: allMessages,
      path: "/",
      api: panel({
        "GET /api/v1/hosting/overview": () =>
          json({
            accounts: 0,
            active: 0,
            suspended: 0,
            terminated: 0,
            overLimit: 0,
            warning: 0,
            throttled: 0,
          }),
      }),
    });
    expect(await screen.findByText("No hosting accounts yet")).toBeInTheDocument();
    expect(screen.queryByText(/0 active/)).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open an account" })).toHaveAttribute(
      "href",
      "/hosting/open",
    );
  });
});

describe("customer notices", () => {
  const noticeKind: Kind = {
    ...webhookKind,
    name: "hosting.notice",
    module: "hosting",
    title: "Customer notice",
    plural: "notices",
    description: "A notice to customers, such as an incident or planned maintenance.",
    prefix: "ntc",
    path: "/api/v1/hosting/notices",
    actions: [
      {
        name: "send",
        title: "Send",
        summary: "Email the notice to the customers it is for",
        description: "Sends the notice by email.",
        risk: "medium",
        event: "hosting.notice.sent",
      },
    ],
    indexes: [],
    events: [],
    ui: { icon: "megaphone", titleField: "subject", subtitleField: "severity" },
  };
  const notice = {
    id: "ntc_01",
    kind: "hosting.notice",
    scope: { level: "server" },
    revision: 1,
    createdAt: now,
    updatedAt: now,
    spec: { subject: "Planned maintenance on Sunday night", body: "We'll be back by 2am." },
    status: { phase: "ready" },
  };
  const api = () =>
    panel({
      "GET /api/v1/kinds": () => json({ kinds: [noticeKind] }),
      "GET /api/v1/hosting/notices": () => json({ items: [notice] }),
    });

  it("have a place among the hosting screens, for those who may read them", async () => {
    const user = userEvent.setup();
    renderShell({ modules: [hosting], messages: allMessages, path: "/hosting", api: api() });
    const nav = await screen.findByRole("navigation", { name: "Main" });
    await user.click(within(nav).getByRole("button", { name: "Pages of Hosting business" }));
    const list = within(nav).getByRole("list", { name: "Hosting business" });
    const link = within(list).getByRole("link", { name: "Notices" });
    expect(link).toHaveAttribute("href", "/hosting/notices");
    await user.click(link);
    expect(await screen.findByText("Planned maintenance on Sunday night")).toBeInTheDocument();
  });

  it("stay out of the navigation of those who may not", async () => {
    const user = userEvent.setup();
    renderShell({
      modules: [hosting],
      messages: allMessages,
      path: "/hosting",
      api: api(),
      can: (permission) => permission !== "hosting.notice.read",
    });
    const nav = await screen.findByRole("navigation", { name: "Main" });
    await user.click(within(nav).getByRole("button", { name: "Pages of Hosting business" }));
    const list = within(nav).getByRole("list", { name: "Hosting business" });
    expect(within(list).getByRole("link", { name: "Customers" })).toBeInTheDocument();
    expect(within(list).queryByRole("link", { name: "Notices" })).not.toBeInTheDocument();
  });
});

describe("the module's helpers", () => {
  it("make a short name from a customer's name", () => {
    expect(slugFrom("Acme Widgets, Inc.")).toBe("acmewidgetsinc");
    expect(slugFrom("42 Bakery")).toBe("bakery");
    expect(slugFrom("A very long company name indeed")).toHaveLength(16);
  });

  it("find the limit an account is closest to", () => {
    expect(worstLine(customers[0]?.status?.usage)?.meter).toBe("hosting.disk");
    expect(worstLine([])).toBeUndefined();
    expect(worstLine(null)).toBeUndefined();
    // An account that uses nothing yet is close to no limit.
    expect(worstLine([line("hosting.disk", "Disk space", 0, 10 * gib, "bytes")])).toBeUndefined();
  });

  it("take sizes in GiB and leave empty limits out", () => {
    expect(toInput(10 * gib, "bytes")).toBe("10");
    expect(fromInput("2.5", "bytes")).toBe(2.5 * gib);
    expect(fromInput("", "count")).toBeUndefined();
    expect(fromInput("5", "count")).toBe(5);
    expect(toInput(undefined, "count")).toBe("");
  });

  it("make a plan's code from its name", () => {
    expect(codeFrom("Business Pro")).toBe("business-pro");
  });

  it("split lists people type", () => {
    expect(words("ns1.example.net\nns2.example.net, ns3.example.net")).toEqual([
      "ns1.example.net",
      "ns2.example.net",
      "ns3.example.net",
    ]);
  });

  it("say what a meter's amounts are per", () => {
    expect(perOf("per-hour")).toBe("hour");
    expect(perOf("bytes-per-month")).toBe("month");
    expect(perOf("bytes")).toBe("none");
  });

  it("lay out the last days' highest values, oldest first, with gaps", () => {
    const today = new Date("2026-10-19T08:00:00Z");
    expect(
      dailyValues(
        [
          { day: "2026-10-16", value: 3 },
          { day: "2026-10-18", value: 5 },
          { day: "2026-10-19", value: 4 },
          { day: "2026-09-01", value: 9 },
        ],
        4,
        today,
      ),
    ).toEqual([3, null, 5, 4]);
    expect(dailyValues(null, 2, today)).toEqual([null, null]);
  });

  it("set a meter's own action, or leave it to the plan's", () => {
    expect(withMeterAction(undefined, "hosting.disk", "suspend")).toEqual({
      "hosting.disk": "suspend",
    });
    expect(withMeterAction({ "hosting.disk": "suspend" }, "hosting.disk", "plan")).toBeUndefined();
    expect(withMeterAction({ "hosting.disk": "suspend" }, "mail.sent", "throttle")).toEqual({
      "hosting.disk": "suspend",
      "mail.sent": "throttle",
    });
  });

  it("offer an account its seller's plans that aren't retired, and the one it is on", () => {
    const plan = (id: string, scope: Plan["scope"], retired = false) =>
      ({ id, scope, spec: { name: id, code: id, retired } }) as Plan;
    const plans = [
      plan("plan_server", { level: "server" }),
      plan("plan_old", { level: "server" }, true),
      plan("plan_theirs", { level: "reseller", id: "rsl_bright" }),
      plan("plan_other", { level: "reseller", id: "rsl_other" }),
    ];
    expect(plansFor(plans, "server", "plan_old").map((p) => p.id)).toEqual([
      "plan_server",
      "plan_old",
    ]);
    expect(plansFor(plans, "reseller:rsl_bright", "plan_theirs").map((p) => p.id)).toEqual([
      "plan_theirs",
    ]);
  });

  it("read every page of a list", async () => {
    const pages: Record<string, { items: number[]; next?: string }> = {
      "": { items: [1, 2], next: "b" },
      b: { items: [3], next: "c" },
      c: { items: [] },
    };
    const asked: string[] = [];
    const all = await allPages(async (cursor) => {
      asked.push(cursor ?? "");
      return pages[cursor ?? ""] ?? { items: [] };
    });
    expect(all).toEqual([1, 2, 3]);
    expect(asked).toEqual(["", "b", "c"]);
  });

  it("find the variables an email doesn't have", () => {
    expect(unknownVariables("Welcome, {name}! Your plan is {plan}.", "welcome")).toEqual([]);
    expect(unknownVariables("{name} {removeAt} {nope}", "welcome")).toEqual(["removeAt", "nope"]);
    expect(unknownVariables("Until {removeAt, date, long}", "terminated")).toEqual([]);
  });
});

describe("the customers screen", () => {
  it("lists every account with its plan, state and the limit it is closest to", async () => {
    show("/hosting");
    const table = await screen.findByRole("table");
    const acme = await within(table).findByRole("row", { name: /Acme/ });
    expect(within(acme).getByText("Starter")).toBeInTheDocument();
    expect(within(acme).getByText("Disk space at 92%")).toBeInTheDocument();
    const bolt = within(table).getByRole("row", { name: /Bolt/ });
    expect(within(bolt).getByText("Suspended")).toBeInTheDocument();
    const core = within(table).getByRole("row", { name: /Core/ });
    expect(within(core).getByText("Slowed down")).toBeInTheDocument();
  });

  it("shows only the accounts of a state", async () => {
    show("/hosting");
    const table = await screen.findByRole("table");
    await within(table).findByRole("row", { name: /Acme/ });
    await userEvent.click(screen.getByRole("tab", { name: "Suspended" }));
    await waitFor(() =>
      expect(within(table).queryByRole("row", { name: /Acme/ })).not.toBeInTheDocument(),
    );
    expect(within(table).getByRole("row", { name: /Bolt/ })).toBeInTheDocument();
    await userEvent.click(screen.getByRole("tab", { name: "Near or over a limit" }));
    expect(await within(table).findByRole("row", { name: /Core/ })).toBeInTheDocument();
    expect(within(table).queryByRole("row", { name: /Bolt/ })).not.toBeInTheDocument();
  });
});

describe("the customer screen", () => {
  it("says where a suspended account's visitors see the suspension page", async () => {
    const bolt = customer(
      "cust_bolt",
      "acct_bolt",
      { state: "suspended" },
      {
        plan: { name: "Starter" },
        state: "suspended",
        suspendedAt: now,
        usage: [],
        hosts: ["bolt.example.com"],
        ports: [62000],
      },
    );
    renderShell({
      modules: [hosting],
      messages: allMessages,
      path: "/hosting/customers/cust_bolt",
      api: panel({ "GET /api/v1/hosting/customers/cust_bolt": () => json(bolt) }),
    });
    expect(await screen.findByText("Addresses that show the suspension page")).toBeInTheDocument();
    expect(screen.getByText("bolt.example.com, localhost:62000")).toBeInTheDocument();
  });

  it("suspends an account for the reason chosen, after a preview", async () => {
    const sent: unknown[] = [];
    const kind = {
      ...webhookKind,
      name: "hosting.customer",
      module: "hosting",
      title: "Customer",
      plural: "customers",
      prefix: "cust",
      scope: "account",
      path: "/api/v1/hosting/customers",
      actions: [
        {
          name: "suspend",
          title: "Suspend",
          summary: "Suspend the account, keeping its data",
          description: "Freezes the account's processes.",
          risk: "medium",
          hasInput: true,
        },
      ],
    };
    const api = panel({
      "GET /api/v1/kinds": () => json({ kinds: [kind] }),
      "GET /api/v1/hosting/customers/cust_acme": () => json(customers[0]),
      "POST /api/v1/hosting/customers/cust_acme/actions/suspend": async (request) => {
        sent.push({
          dryRun: new URL(request.url).searchParams.get("dryRun"),
          input: await request.json(),
        });
        return json(
          changeSet({
            title: "Suspend customer",
            changes: [
              {
                op: "action",
                action: "suspend",
                kind: "hosting.customer",
                id: "cust_acme",
                scope: { level: "account", id: "acct_acme" },
                source: { type: "request" },
                diff: [{ path: "state", op: "replace", before: "active", after: "suspended" }],
              },
            ],
          } as Parameters<typeof changeSet>[0]),
        );
      },
    });
    renderShell({
      modules: [hosting],
      messages: allMessages,
      path: "/hosting/customers/cust_acme",
      api,
    });
    await userEvent.click(await screen.findByRole("button", { name: "Suspend" }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.click(within(dialog).getByRole("combobox", { name: "Why" }));
    await userEvent.click(await screen.findByRole("option", { name: "Abuse" }));
    await userEvent.type(within(dialog).getByRole("textbox", { name: "Message" }), "Sending spam");
    await userEvent.click(within(dialog).getByRole("button", { name: "Preview the change" }));
    expect(await within(dialog).findByText("Suspend customer")).toBeInTheDocument();
    expect(sent).toEqual([{ dryRun: "true", input: { reason: "abuse", message: "Sending spam" } }]);
  });
});

describe("the usage screen", () => {
  it("puts the accounts closest to their limits first", async () => {
    show("/hosting/usage");
    const table = await screen.findByRole("table");
    // The panel names the meters it knows in its own words.
    await within(table).findByRole("row", { name: /Sending rate/ });
    const rows = within(table).getAllByRole("row").slice(1);
    expect(rows.map((r) => within(r).getAllByRole("cell")[1]?.textContent)).toEqual([
      "Sending rate",
      "Disk space",
      "Sites",
    ]);
    expect(within(rows[0] as HTMLElement).getByText("120 of 100 an hour")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("switch", { name: "Only close to or over a limit" }));
    await waitFor(() =>
      expect(within(table).queryByRole("row", { name: /Sites/ })).not.toBeInTheDocument(),
    );
  });
});

describe("an account's usage", () => {
  it("shows each meter's trend once two days were measured", async () => {
    const today = new Date().toISOString().slice(0, 10);
    const yesterday = new Date(Date.now() - 86_400_000).toISOString().slice(0, 10);
    renderWithProviders(
      <UsageList
        lines={[
          line("hosting.disk", "Disk space", 9.2 * gib, 10 * gib, "bytes"),
          line("web.sites", "Sites", 2, 5),
        ]}
        days={7}
        history={{
          "hosting.disk": [
            { day: yesterday, value: 8 * gib },
            { day: today, value: 9.2 * gib },
          ],
          "web.sites": [{ day: today, value: 2 }],
        }}
      />,
      { messages: { ...allMessages, ...screenCatalog } },
    );
    expect(
      await screen.findByRole("img", { name: "Disk space over the last 7 days, 9.2 GiB now" }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("img", { name: /^Sites over/ })).not.toBeInTheDocument();
  });
});

describe("the suspensions screen", () => {
  it("lists the accounts held back, with why", async () => {
    show("/hosting/suspensions");
    const table = await screen.findByRole("table");
    const bolt = await within(table).findByRole("row", { name: /Bolt/ });
    expect(within(bolt).getByText("Unpaid bill")).toBeInTheDocument();
    const core = within(table).getByRole("row", { name: /Core/ });
    expect(within(core).getByText("Too many processes")).toBeInTheDocument();
    // One the panel slowed down says which limit, in the person's words.
    const dash = within(table).getByRole("row", { name: /Dash/ });
    expect(within(dash).getByText("Stayed over its Bandwidth limit")).toBeInTheDocument();
    expect(within(table).queryByRole("row", { name: /Acme/ })).not.toBeInTheDocument();
  });
});

describe("rewording a customer email", () => {
  it("starts from the words it has now and shows how it reads", async () => {
    const asked: Record<string, unknown>[] = [];
    const kind = {
      ...webhookKind,
      name: "hosting.email_template",
      module: "hosting",
      title: "Customer email",
      plural: "email-templates",
      prefix: "etpl",
      scope: "server",
      path: "/api/v1/hosting/email-templates",
      actions: [],
    };
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds: [kind] }),
      "GET /api/v1/hosting/email-templates": () => json({ items: [] }),
      "POST /api/v1/hosting/emails/preview": async (request) => {
        const body = (await request.json()) as Record<string, unknown>;
        asked.push(body);
        const subject = String(body.subject ?? "Your hosting account {account} is ready");
        return json({
          subject: subject.replace("{account}", "Example Shop").replace("{name}", "Jo Doe"),
          text: "Hello Jo Doe,\n\nYour hosting account Example Shop is ready.\n\nRacksail",
          words: {
            subject: "Your hosting account {account} is ready",
            body: "Your hosting account {account} is ready.",
            own: false,
          },
        });
      },
    });
    renderWithProviders(<EmailSettings />, { api, messages: { ...allMessages, ...screenCatalog } });
    const reword = await screen.findAllByRole("button", { name: "Reword" });
    await userEvent.click(reword[0] as HTMLElement);
    const dialog = await screen.findByRole("dialog");
    const subject = within(dialog).getByRole("textbox", { name: /Subject/ });
    await waitFor(() => expect(subject).toHaveValue("Your hosting account {account} is ready"));
    expect(
      await within(dialog).findByText("Your hosting account Example Shop is ready"),
    ).toBeInTheDocument();
    await userEvent.clear(subject);
    await userEvent.type(subject, "Welcome, {{name}");
    expect(await within(dialog).findByText("Welcome, Jo Doe")).toBeInTheDocument();
    expect(asked.at(-1)).toMatchObject({
      template: "welcome",
      owner: "server",
      subject: "Welcome, {name}",
    });

    // Words with a variable the email doesn't have, or none at all, aren't sent.
    await userEvent.type(subject, " {{plan} {{nope}");
    await userEvent.click(within(dialog).getByRole("button", { name: "Preview the change" }));
    expect(within(dialog).getByText("One field needs attention.")).toBeInTheDocument();
    expect(
      within(dialog).getByText("This email has no {nope}. Use the variables above."),
    ).toBeInTheDocument();
    expect(subject).toHaveFocus();
    await userEvent.clear(subject);
    expect(within(dialog).getByText("Fill in this field.")).toBeInTheDocument();
  });
});

describe("the customer emails", () => {
  it("show which emails have words of their own, per language", async () => {
    const api = fakeApi({
      "GET /api/v1/hosting/email-templates": () =>
        json({
          items: [
            {
              id: "etpl_1",
              kind: "hosting.email_template",
              scope: { level: "server" },
              spec: {
                template: "welcome",
                locale: "de",
                subject: "Willkommen, {name}",
                body: "Hallo",
              },
              createdAt: now,
              updatedAt: now,
              generation: 1,
              revision: 1,
            },
          ],
        }),
    });
    renderWithProviders(<EmailSettings />, { api, messages: { ...allMessages, ...screenCatalog } });
    expect(await screen.findByText("Willkommen, {name}")).toBeInTheDocument();
    expect(screen.getByText("In de")).toBeInTheDocument();
    expect(screen.getAllByText("Racksail's words, in each customer's language")).toHaveLength(
      emailTemplates.length - 1,
    );
  });
});

describe("a reseller", () => {
  const reseller = {
    id: "rsl_bright",
    kind: "hosting.reseller",
    scope: { level: "reseller", id: "rsl_bright" },
    spec: { name: "Brightweb" },
    status: { phase: "ready", accounts: 0 },
    createdAt: now,
    updatedAt: now,
    generation: 1,
    revision: 1,
  };

  it("is removed with everything it has, after a preview", async () => {
    const sent: string[] = [];
    const api = panel({
      "GET /api/v1/hosting/resellers/rsl_bright": () => json(reseller),
      "POST /api/v1/hosting/resellers/rsl_bright/removal": (request) => {
        sent.push(new URL(request.url).searchParams.get("dryRun") ?? "");
        return json(
          changeSet({
            title: "Remove the reseller Brightweb with everything it has",
            changes: [
              {
                op: "delete",
                kind: "hosting.plan",
                id: "plan_bright",
                scope: { level: "reseller", id: "rsl_bright" },
                source: { type: "request" },
              },
              {
                op: "delete",
                kind: "hosting.reseller",
                id: "rsl_bright",
                scope: { level: "reseller", id: "rsl_bright" },
                source: { type: "request" },
              },
            ],
          } as Parameters<typeof changeSet>[0]),
        );
      },
    });
    renderShell({
      modules: [hosting],
      messages: allMessages,
      path: "/hosting/resellers/rsl_bright",
      api,
    });
    await userEvent.click(await screen.findByRole("button", { name: "Remove" }));
    const dialog = await screen.findByRole("dialog", { name: /Remove Brightweb/ });
    await waitFor(() => expect(sent).toEqual(["true"]));
    expect(dialog).toBeInTheDocument();
  });
});

describe("a reseller's own people", () => {
  it("see what the reseller may sell of each meter, without changing it", async () => {
    const asked: string[] = [];
    const api = panel({
      "GET /api/v1/hosting/resellers/rsl_bright": () =>
        json({
          id: "rsl_bright",
          kind: "hosting.reseller",
          scope: { level: "reseller", id: "rsl_bright" },
          spec: { name: "Brightweb", allocation: { accounts: 20, limits: { "web.sites": 50 } } },
          status: { phase: "ready", accounts: 3 },
          createdAt: now,
          updatedAt: now,
          generation: 1,
          revision: 1,
        }),
      "GET /api/v1/hosting/meters": (request) => {
        asked.push(new URL(request.url).searchParams.get("scope") ?? "");
        return json({
          meters: [
            { name: "web.sites", title: "Sites", unit: "count", module: "web", available: true },
          ],
        });
      },
    });
    renderShell({
      modules: [hosting],
      messages: allMessages,
      path: "/hosting/resellers/rsl_bright/edit",
      api,
      can: (permission) => permission !== "hosting.reseller.create",
    });
    const sites = await screen.findByRole("spinbutton", { name: "Sites" });
    expect(sites).toHaveValue(50);
    expect(sites).toBeDisabled();
    expect(asked).toEqual(["reseller:rsl_bright"]);
  });
});

describe("changing a customer's plan or limits", () => {
  it("offers its seller's plans and sends the limits of its own, after a preview", async () => {
    const sent: unknown[] = [];
    const kind = {
      ...webhookKind,
      name: "hosting.customer",
      module: "hosting",
      title: "Customer",
      plural: "customers",
      prefix: "cust",
      scope: "account",
      path: "/api/v1/hosting/customers",
      actions: [],
    };
    const plan = (id: string, name: string, scope: Record<string, string>, retired = false) => ({
      id,
      kind: "hosting.plan",
      scope,
      spec: { name, code: id, retired },
      createdAt: now,
      updatedAt: now,
      generation: 1,
      revision: 1,
    });
    const api = panel({
      "GET /api/v1/kinds": () => json({ kinds: [kind] }),
      "GET /api/v1/hosting/customers/cust_acme": () => json(customers[0]),
      "GET /api/v1/hosting/plans": () =>
        json({
          items: [
            plan("plan_starter", "Starter", { level: "server" }),
            plan("plan_business", "Business", { level: "server" }),
            plan("plan_old", "Old", { level: "server" }, true),
            plan("plan_theirs", "Theirs", { level: "reseller", id: "rsl_bright" }),
          ],
        }),
      "GET /api/v1/hosting/meters": () =>
        json({ meters: [{ name: "hosting.disk", title: "Disk space", unit: "bytes" }] }),
      "PUT /api/v1/hosting/customers/cust_acme": async (request) => {
        sent.push(await request.json());
        return json(
          changeSet({
            title: "Change customer",
            changes: [
              {
                op: "update",
                kind: "hosting.customer",
                id: "cust_acme",
                scope: { level: "account", id: "acct_acme" },
                source: { type: "request" },
              },
            ],
          } as Parameters<typeof changeSet>[0]),
        );
      },
    });
    renderShell({
      modules: [hosting],
      messages: allMessages,
      path: "/hosting/customers/cust_acme/edit",
      api,
    });
    const picker = await screen.findByRole("combobox", { name: /Plan/ });
    await waitFor(() => expect(picker).toHaveTextContent("Starter"));
    await userEvent.click(picker);
    const options = (await screen.findAllByRole("option")).map((o) => o.textContent);
    expect(options).toEqual(["Starter", "Business"]);
    await userEvent.click(screen.getByRole("option", { name: "Business" }));
    await userEvent.type(screen.getByRole("spinbutton", { name: "Disk space (GiB)" }), "20");
    await userEvent.click(screen.getByRole("button", { name: "Preview the change" }));
    await screen.findByRole("dialog");
    await waitFor(() =>
      expect(sent[0]).toMatchObject({
        spec: { plan: "plan_business", overrides: { "hosting.disk": 20 * gib } },
      }),
    );
  });
});

describe("the plan and reseller editors", () => {
  const kindOf = (name: string, plural: string, scope: string) => ({
    ...webhookKind,
    name,
    module: "hosting",
    title: name,
    plural,
    prefix: plural.slice(0, 3),
    scope,
    path: `/api/v1/hosting/${plural}`,
    actions: [],
  });
  const kinds = () =>
    json({
      kinds: [
        kindOf("hosting.plan", "plans", "server"),
        kindOf("hosting.reseller", "resellers", "reseller"),
      ],
    });
  const meters = [
    { name: "hosting.disk", title: "Disk space", unit: "bytes", module: "hosting", count: false },
    { name: "web.sites", title: "Sites", unit: "count", module: "web", count: true },
  ];
  const preview = (title: string, kind: string) =>
    json(
      changeSet({
        title,
        changes: [
          {
            op: "create",
            kind,
            id: "x_new",
            scope: { level: "server" },
            source: { type: "request" },
          },
        ],
      } as Parameters<typeof changeSet>[0]),
    );

  it("makes a plan with the limits typed, after a preview", async () => {
    const sent: { dryRun: string | null; body: { spec: Record<string, unknown> } }[] = [];
    const api = panel({
      "GET /api/v1/kinds": kinds,
      "GET /api/v1/hosting/meters": () => json({ meters }),
      "POST /api/v1/hosting/plans": async (request) => {
        sent.push({
          dryRun: new URL(request.url).searchParams.get("dryRun"),
          body: await request.json(),
        });
        return preview("Add the plan Starter", "hosting.plan");
      },
    });
    renderShell({ modules: [hosting], messages: allMessages, path: "/hosting/plans/new", api });
    // Sent before it's named, it says its name and code are missing.
    await userEvent.click(await screen.findByRole("button", { name: "Preview the change" }));
    expect(screen.getByText("2 fields need attention.")).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: /^Name/ })).toHaveFocus();
    expect(sent).toHaveLength(0);
    await userEvent.type(await screen.findByRole("textbox", { name: /^Name/ }), "Starter");
    await userEvent.type(await screen.findByRole("spinbutton", { name: "Disk space (GiB)" }), "10");
    await userEvent.click(screen.getByRole("button", { name: "Preview the change" }));
    const dialog = await screen.findByRole("dialog");
    expect(await within(dialog).findByText("Add the plan Starter")).toBeInTheDocument();
    expect(sent).toHaveLength(1);
    expect(sent[0]?.dryRun).toBe("true");
    expect(sent[0]?.body.spec).toMatchObject({
      name: "Starter",
      limits: { "hosting.disk": 10 * gib },
    });
  });

  const reseller = {
    id: "rsl_bright",
    kind: "hosting.reseller",
    scope: { level: "reseller", id: "rsl_bright" },
    spec: {
      name: "Brightweb",
      allocation: { accounts: 50, limits: { "hosting.disk": 8 * gib }, resources: { cpu: 400 } },
      branding: { panelHostname: "panel.brightweb.example" },
      addresses: ["203.0.113.20"],
    },
    status: { phase: "ready", accounts: 3 },
    createdAt: now,
    updatedAt: now,
    generation: 1,
    revision: 4,
  };

  it("gives a reseller its allocation, as an admin types it, after a preview", async () => {
    const sent: { dryRun: string | null; body: { spec: Record<string, unknown> } }[] = [];
    const api = panel({
      "GET /api/v1/kinds": kinds,
      "GET /api/v1/hosting/meters": () => json({ meters }),
      "GET /api/v1/hosting/resellers/rsl_bright": () => json(reseller),
      "PUT /api/v1/hosting/resellers/rsl_bright": async (request) => {
        sent.push({
          dryRun: new URL(request.url).searchParams.get("dryRun"),
          body: await request.json(),
        });
        return preview("Change the reseller Brightweb", "hosting.reseller");
      },
    });
    renderShell({
      modules: [hosting],
      messages: allMessages,
      path: "/hosting/resellers/rsl_bright/edit",
      api,
    });
    const disk = await screen.findByRole("spinbutton", { name: "Disk space (GiB)" });
    await waitFor(() => expect(disk).toHaveValue(8));
    await userEvent.clear(disk);
    await userEvent.type(disk, "20");
    await userEvent.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(
      await within(await screen.findByRole("dialog")).findByText("Change the reseller Brightweb"),
    ).toBeInTheDocument();
    expect(sent[0]?.body.spec).toMatchObject({
      allocation: { accounts: 50, limits: { "hosting.disk": 20 * gib }, resources: { cpu: 400 } },
      addresses: ["203.0.113.20"],
    });
  });

  it("lets a reseller's own people change its brand, keeping the allocation as it is", async () => {
    const sent: { body: { spec: Record<string, unknown> } }[] = [];
    const askedMeters: string[] = [];
    const api = panel({
      "GET /api/v1/kinds": kinds,
      // Someone who may not read the reseller's plans doesn't see its meters.
      "GET /api/v1/hosting/meters": (request) => {
        askedMeters.push(new URL(request.url).searchParams.get("scope") ?? "");
        return json({ title: "Forbidden", status: 403 }, 403);
      },
      "GET /api/v1/hosting/resellers/rsl_bright": () => json(reseller),
      "PUT /api/v1/hosting/resellers/rsl_bright": async (request) => {
        sent.push({ body: await request.json() });
        return preview("Change the reseller Brightweb", "hosting.reseller");
      },
    });
    renderShell({
      modules: [hosting],
      messages: allMessages,
      path: "/hosting/resellers/rsl_bright/edit",
      api,
      // A reseller's people hold its permissions, but not the server's.
      can: (permission) => permission !== "hosting.reseller.create",
    });
    const email = await screen.findByRole("textbox", { name: "Support email" });
    expect(screen.getByRole("spinbutton", { name: "Accounts" })).toBeDisabled();
    expect(screen.queryByRole("spinbutton", { name: "Disk space (GiB)" })).toBeNull();
    await userEvent.type(email, "help@brightweb.example");
    await userEvent.click(screen.getByRole("button", { name: "Preview the change" }));
    await screen.findByRole("dialog");
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.body.spec).toMatchObject({
      allocation: reseller.spec.allocation,
      addresses: ["203.0.113.20"],
      branding: {
        panelHostname: "panel.brightweb.example",
        supportEmail: "help@brightweb.example",
      },
    });
    expect(askedMeters).toEqual(["reseller:rsl_bright"]);
  });

  it("offers removing a reseller only to the server's admins", async () => {
    renderShell({
      modules: [hosting],
      messages: allMessages,
      path: "/hosting/resellers/rsl_bright",
      api: panel({ "GET /api/v1/hosting/resellers/rsl_bright": () => json(reseller) }),
      can: (permission) => permission !== "hosting.reseller.create",
    });
    expect(await screen.findByRole("link", { name: "Edit" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Remove" })).toBeNull();
  });
});

describe("the shell's new customer", () => {
  it("opens an account on a plan rather than a customer named new", async () => {
    show("/hosting/customers/new");
    expect(await screen.findByRole("heading", { name: "Open an account" })).toBeInTheDocument();
  });

  it("says what a new account still needs when it's sent without it", async () => {
    const sent: unknown[] = [];
    renderShell({
      modules: [hosting],
      messages: allMessages,
      path: "/hosting/customers/new",
      api: panel({
        "POST /api/v1/hosting/provisioning/accounts": async (request) => {
          sent.push(await request.json());
          return json({ changeSet: changeSet({ title: "Open Acme" }) });
        },
      }),
    });
    const dialog = await screen.findByRole("dialog", { name: "Open an account" });
    await userEvent.type(within(dialog).getByRole("textbox", { name: /^Customer name/ }), "  ");
    await userEvent.click(within(dialog).getByRole("button", { name: "Preview the change" }));
    expect(within(dialog).getByText("3 fields need attention.")).toBeInTheDocument();
    expect(within(dialog).getByRole("textbox", { name: /^Customer name/ })).toHaveFocus();
    expect(within(dialog).getByText("Choose one of the options.")).toBeInTheDocument();
    expect(sent).toEqual([]);
  });
});

describe("an account without a plan", () => {
  it("says to choose one when it's sent without one", async () => {
    const sent: unknown[] = [];
    const api = panel({
      "GET /api/v1/kinds": () =>
        json({
          kinds: [
            {
              ...webhookKind,
              name: "hosting.customer",
              module: "hosting",
              plural: "customers",
              prefix: "cust",
              scope: "account",
              path: "/api/v1/hosting/customers",
              actions: [],
            },
          ],
        }),
      "GET /api/v1/hosting/customers": () => json({ items: [] }),
      "POST /api/v1/hosting/customers": async (request) => {
        sent.push(await request.json());
        return json(changeSet({ title: "Put New on a plan" }));
      },
    });
    renderWithProviders(
      <AccountTab
        kind="core.account"
        resource={{ ...account("acct_new", "New", "new"), scope: { level: "server" } }}
      />,
      { api, messages: { ...allMessages, ...screenCatalog } },
    );
    await userEvent.click(await screen.findByRole("button", { name: "Preview the change" }));
    expect(screen.getByText("One field needs attention.")).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: /^Plan/ })).toHaveFocus();
    expect(sent).toEqual([]);
  });
});

describe("a new reseller", () => {
  it("says its name is missing when it's sent without one", async () => {
    const sent: unknown[] = [];
    renderShell({
      modules: [hosting],
      messages: allMessages,
      path: "/hosting/resellers/new",
      api: panel({
        "GET /api/v1/kinds": () =>
          json({
            kinds: [
              {
                ...webhookKind,
                name: "hosting.reseller",
                module: "hosting",
                plural: "resellers",
                prefix: "rsl",
                scope: "reseller",
                path: "/api/v1/hosting/resellers",
                actions: [],
              },
            ],
          }),
        "GET /api/v1/hosting/meters": () => json({ meters: [] }),
        "POST /api/v1/hosting/resellers": async (request) => {
          sent.push(await request.json());
          return json(changeSet({ title: "Add the reseller" }));
        },
      }),
    });
    await userEvent.click(await screen.findByRole("button", { name: "Preview the change" }));
    expect(screen.getByText("One field needs attention.")).toBeInTheDocument();
    // Its name comes first, before its name servers.
    expect(screen.getAllByRole("textbox", { name: /^Name/ })[0]).toHaveFocus();
    expect(sent).toEqual([]);
  });
});
